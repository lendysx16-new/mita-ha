"""Geo lists for routing rules: JSON rule sets and geosite/geoip .dat files."""
import copy
import hashlib
import ipaddress
import json
import mmap
import os
import re
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from http.client import HTTPException
from pathlib import Path

from . import routing, storage


GEO_REFRESH_INTERVAL = 24 * 60 * 60
GEO_MAX_BYTES = 4 * 1024 * 1024
GEO_DESTINATION_LIMIT = 16384


class NoGeoRedirects(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        # A repository URL must not turn into a request to another service.
        return None


# Categories by name ("geosite:youtube", "geoip:telegram") come from MetaCubeX's
# meta-rules-dat, whose "sing" branch has one sing-box source rule set per category.
GEO_CATEGORY_URL = "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/sing/geo/{kind}/{name}.json"
GEO_CATEGORY_RE = re.compile(r"(geosite|geoip):([a-z0-9][a-z0-9_.!@-]{0,99})")
GEO_LISTS_PER_POLICY = 8


def geo_label(url):
    """Show a category URL as geosite:name / geoip:name, anything else as the URL."""
    for kind in ("geosite", "geoip"):
        prefix, suffix = GEO_CATEGORY_URL.format(kind=kind, name="\0").split("\0")
        if url.startswith(prefix) and url.endswith(suffix):
            return f"{kind}:{url[len(prefix):-len(suffix)]}"
    return url


def normalize_geo_urls(urls):
    if not isinstance(urls, list) or len(urls) > GEO_LISTS_PER_POLICY:
        raise ValueError(f"provide up to {GEO_LISTS_PER_POLICY} GeoSite / GeoIP categories or GitHub links")
    normalized = []
    for url in urls:
        if not isinstance(url, str) or len(url) > 2048:
            raise ValueError("invalid GitHub Geo URL")
        if not url.strip().lower().startswith(("http://", "https://")):
            match = GEO_CATEGORY_RE.fullmatch(url.strip().lower())
            if not match or match.group(2) in (".", ".."):
                raise ValueError(f"{url.strip()!r} is not a category: use geosite:<name>, geoip:<name> or a GitHub link")
            normalized.append(GEO_CATEGORY_URL.format(kind=match.group(1), name=match.group(2)))
            continue
        parsed = urllib.parse.urlsplit(url.strip())
        parts = parsed.path.split("/")[1:]
        if (parsed.scheme != "https" or parsed.query or parsed.fragment
                or not all(re.fullmatch(r"[A-Za-z0-9_.!@-]+", part) and part not in (".", "..")
                           for part in parts)):
            raise ValueError("use an HTTPS GitHub link to a source JSON file")
        if parsed.netloc == "github.com" and len(parts) >= 5 and parts[2] == "blob":
            parts.pop(2)
        elif parsed.netloc != "raw.githubusercontent.com":
            raise ValueError("use github.com/.../blob/... or raw.githubusercontent.com")
        if len(parts) < 4 or not parts[-1].lower().endswith(".json"):
            raise ValueError("Geo links must point to a source .json file")
        normalized.append("https://raw.githubusercontent.com/" + "/".join(parts))
    return list(dict.fromkeys(normalized))


GEO_RULE_SET_VERSIONS = (1, 2, 3)
GEO_DOMAIN_KEYS = ("domain", "domain_suffix", "domain_keyword", "domain_regex")


def validate_rule_set(source, label):
    """Light check of a sing-box *source* rule set; sing-box validates the rest on start."""
    if (not isinstance(source, dict) or type(source.get("version")) is not int
            or source["version"] not in GEO_RULE_SET_VERSIONS
            or not isinstance(source.get("rules"), list) or not source["rules"]
            or not all(isinstance(rule, dict) for rule in source["rules"])):
        raise ValueError(f"{label} is not a sing-box source rule set (version 1-3 with rules)")
    return source


def rule_set_counts(source):
    """Entry counts per kind for the admin UI."""
    counts = {"domains": 0, "ip_ranges": 0}
    stack = list(source.get("rules", []))
    while stack:
        rule = stack.pop()
        stack.extend(r for r in rule.get("rules", []) if isinstance(r, dict))
        for key, value in rule.items():
            size = len(value) if isinstance(value, list) else 1 if isinstance(value, str) else 0
            if key in GEO_DOMAIN_KEYS:
                counts["domains"] += size
            elif key == "ip_cidr":
                counts["ip_ranges"] += size
    return counts


def fetch_geo_json(item):
    """Download a sing-box source rule set: a MetaCubeX category or a GitHub link."""
    url = normalize_geo_urls([item])[0]
    opener = urllib.request.build_opener(NoGeoRedirects())
    try:
        with opener.open(url, timeout=8) as response:
            payload = response.read(GEO_MAX_BYTES + 1)
    except urllib.error.HTTPError as exc:
        hint = " (no such category?)" if exc.code == 404 else ""
        raise ValueError(f"could not download {geo_label(url)}: HTTP {exc.code}{hint}") from exc
    except (OSError, ValueError, HTTPException) as exc:
        raise ValueError(f"could not download {geo_label(url)}") from exc
    if len(payload) > GEO_MAX_BYTES:
        raise ValueError(f"{geo_label(url)} exceeds {GEO_MAX_BYTES // (1024 * 1024)} MiB")
    try:
        source = json.loads(payload)
    except (ValueError, RecursionError) as exc:
        raise ValueError(f"{geo_label(url)} is not valid JSON") from exc
    return validate_rule_set(source, geo_label(url))


def policy_geo_urls(settings):
    urls = []
    for rule in (settings.get("egress") or {}).get("rules", []):
        if isinstance(rule, dict) and isinstance(rule.get("geoUrls"), list):
            urls.extend(url for url in rule["geoUrls"] if isinstance(url, str))
    return list(dict.fromkeys(urls))


# ---------- v2ray geosite.dat / geoip.dat sources ----------
# When a .dat URL is set for a kind, geosite:<name> / geoip:<name> categories are read
# from that file (for example Runet Freedom's ru-blocked) instead of MetaCubeX JSON.
GEO_KINDS = ("geosite", "geoip")
GEO_DAT_HOSTS = {"github.com", "raw.githubusercontent.com", "cdn.jsdelivr.net", "fastly.jsdelivr.net",
                 "testingcf.jsdelivr.net"}
# GitHub release downloads redirect to its asset storage.
GEO_DAT_REDIRECT_HOSTS = GEO_DAT_HOSTS | {"objects.githubusercontent.com", "release-assets.githubusercontent.com"}
GEO_DAT_MAX_BYTES = 128 * 1024 * 1024


def normalize_geo_sources(value):
    if not isinstance(value, dict) or set(value) - set(GEO_KINDS):
        raise ValueError("geo_sources must be an object with geosite and/or geoip URLs")
    sources = {}
    for kind in GEO_KINDS:
        url = value.get(kind, "")
        if not isinstance(url, str) or len(url) > 2048:
            raise ValueError(f"invalid {kind}.dat URL")
        url = url.strip()
        if not url:
            continue
        parsed = urllib.parse.urlsplit(url)
        if (parsed.scheme != "https" or parsed.hostname not in GEO_DAT_HOSTS or parsed.username
                or parsed.port or not parsed.path.lower().endswith(".dat")):
            raise ValueError(f"{kind}.dat must be an https link to a .dat file on GitHub or jsDelivr")
        sources[kind] = url
    return sources


class GeoDatRedirects(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        target = urllib.parse.urlsplit(newurl)
        if target.scheme != "https" or target.hostname not in GEO_DAT_REDIRECT_HOSTS:
            return None  # urllib then raises HTTPError for the redirect status
        return super().redirect_request(req, fp, code, msg, headers, newurl)


def geo_cache_dir():
    return storage.DATA_DIR / "geo-cache"


GEO_DAT_LOCKS = {kind: threading.Lock() for kind in ("geosite", "geoip")}


def fetch_geo_dat(kind, url, force=False):
    """Return a cached .dat path for url, downloading it when missing, stale or forced."""
    with GEO_DAT_LOCKS.get(kind, threading.Lock()):  # one download per kind at a time
        return _fetch_geo_dat(kind, url, force)


def _fetch_geo_dat(kind, url, force):
    directory = geo_cache_dir()
    path, meta_path = directory / f"{kind}.dat", directory / f"{kind}.json"
    meta = storage.load_json(meta_path, {})
    age = time.time() - float(meta.get("downloaded", 0) or 0)
    if not force and path.exists() and meta.get("url") == url and age < GEO_REFRESH_INTERVAL:
        return path
    directory.mkdir(parents=True, exist_ok=True)
    opener = urllib.request.build_opener(GeoDatRedirects())
    handle, temp_name = tempfile.mkstemp(prefix=f".{kind}.", suffix=".download", dir=directory)
    os.close(handle)
    temp = Path(temp_name)
    size = 0
    try:
        with opener.open(urllib.request.Request(url, headers={"User-Agent": "mita-geo"}), timeout=30) as response, \
                temp.open("wb") as out:
            while chunk := response.read(1024 * 1024):
                size += len(chunk)
                if size > GEO_DAT_MAX_BYTES:
                    raise ValueError(f"{kind}.dat exceeds {GEO_DAT_MAX_BYTES // (1024 * 1024)} MiB")
                out.write(chunk)
    except urllib.error.HTTPError as exc:
        temp.unlink(missing_ok=True)
        raise ValueError(f"could not download {kind}.dat: HTTP {exc.code}") from exc
    except (OSError, HTTPException) as exc:
        temp.unlink(missing_ok=True)
        raise ValueError(f"could not download {kind}.dat") from exc
    except ValueError:
        temp.unlink(missing_ok=True)
        raise
    if not size:
        temp.unlink(missing_ok=True)
        raise ValueError(f"{kind}.dat is empty")
    temp.replace(path)
    storage.write_json(meta_path, {"url": url, "downloaded": time.time(), "downloaded_at": storage.utc_now(), "bytes": size})
    return path


def geo_dat_status():
    status = {}
    for kind in GEO_KINDS:
        meta = storage.load_json(geo_cache_dir() / f"{kind}.json", {})
        if meta.get("url"):
            status[kind] = {"url": meta["url"], "downloaded_at": meta.get("downloaded_at"), "bytes": meta.get("bytes")}
    return status


def _pb_varint(buf, pos):
    result = shift = 0
    while True:
        if pos >= len(buf) or shift > 63:
            raise ValueError("corrupt .dat file")
        byte = buf[pos]
        pos += 1
        result |= (byte & 0x7F) << shift
        if byte < 0x80:
            return result, pos
        shift += 7


def _pb_fields(buf, start, end):
    """Yield (field, wire_type, value) of one protobuf message; bytes fields as (start, end)."""
    pos = start
    while pos < end:
        key, pos = _pb_varint(buf, pos)
        field, wire = key >> 3, key & 7
        if wire == 0:
            value, pos = _pb_varint(buf, pos)
        elif wire == 2:
            length, pos = _pb_varint(buf, pos)
            value = (pos, pos + length)
            pos += length
        elif wire == 1:
            value, pos = None, pos + 8
        elif wire == 5:
            value, pos = None, pos + 4
        else:
            raise ValueError("corrupt .dat file")
        if pos > end:
            raise ValueError("corrupt .dat file")
        yield field, wire, value


def _pb_text(buf, span):
    return bytes(buf[span[0]:span[1]]).decode("utf-8", "replace")


def read_dat_category(path, kind, name):
    """Extract one category from a v2ray geosite.dat / geoip.dat (GeoSiteList / GeoIPList)."""
    name, _, attribute = name.partition("@")
    with path.open("rb") as handle:
        if os.fstat(handle.fileno()).st_size == 0:
            raise ValueError(f"{kind}.dat is empty")
        with mmap.mmap(handle.fileno(), 0, access=mmap.ACCESS_READ) as buf:
            for field, wire, entry in _pb_fields(buf, 0, len(buf)):
                if field != 1 or wire != 2:
                    continue
                code = next((_pb_text(buf, v) for f, w, v in _pb_fields(buf, *entry) if f == 1 and w == 2), "")
                if code.lower() != name:
                    continue
                if kind == "geosite":
                    return _dat_geosite(buf, entry, attribute)
                return _dat_geoip(buf, entry)
    raise ValueError(f"no category {name!r} in {kind}.dat")


def _dat_geosite(buf, entry, attribute):
    # Domain.Type: 0 keyword, 1 regex, 2 domain (suffix), 3 full (exact)
    keys = {0: "domain_keyword", 1: "domain_regex", 2: "domain_suffix", 3: "domain"}
    values = {key: [] for key in keys.values()}
    for field, wire, span in _pb_fields(buf, *entry):
        if field != 2 or wire != 2:
            continue
        kind, value, attributes = 2, "", set()
        kind_seen = False
        for f, w, v in _pb_fields(buf, *span):
            if f == 1 and w == 0:
                kind, kind_seen = v, True
            elif f == 2 and w == 2:
                value = _pb_text(buf, v)
            elif f == 3 and w == 2:
                attributes.update(_pb_text(buf, av) for af, aw, av in _pb_fields(buf, *v) if af == 1 and aw == 2)
        if not kind_seen:
            kind = 0  # protobuf default: Plain (keyword)
        if (attribute and attribute not in attributes) or kind not in keys or not value:
            continue
        values[keys[kind]].append(value.lower() if kind in (2, 3) else value)
    rule = {key: list(dict.fromkeys(items)) for key, items in values.items() if items}
    if not rule:
        raise ValueError("the category is empty")
    return {"version": 2, "rules": [rule]}


def _dat_geoip(buf, entry):
    ranges = []
    for field, wire, value in _pb_fields(buf, *entry):
        if field == 3 and wire == 0 and value:
            raise ValueError("reverse-match GeoIP categories are not supported")
        if field != 2 or wire != 2:
            continue
        address, prefix = b"", 0
        for f, w, v in _pb_fields(buf, *value):
            if f == 1 and w == 2:
                address = bytes(buf[v[0]:v[1]])
            elif f == 2 and w == 0:
                prefix = v
        try:
            network = ipaddress.ip_network((ipaddress.ip_address(address), prefix), strict=False)
        except ValueError:
            continue
        if network.prefixlen:
            ranges.append(str(network))
    if not ranges:
        raise ValueError("the category has no networks")
    return {"version": 2, "rules": [{"ip_cidr": list(dict.fromkeys(ranges))}]}


def geo_category(item):
    label = geo_label(item)
    return tuple(label.split(":", 1)) if label != item else None


def geo_snapshot_source(item, sources):
    """Where a policy list entry is read from: a .dat URL, or "json" (MetaCubeX / GitHub JSON)."""
    category = geo_category(item)
    return sources.get(category[0], "json") if category else "json"


def geo_rules_dir():
    return geo_cache_dir() / "rules"


GEO_RULE_FILE_RE = re.compile(r"[0-9a-f]{32}\.json")
GEO_RULE_PRUNE_AGE = 60 * 60  # keep fresh unreferenced files: a save may be about to use them


def write_geo_rule_set(rule_set):
    """Store a rule set under its content hash; existing files are never rewritten.

    A failed save or a rollback therefore always finds the files the previous
    settings point to unchanged.
    """
    payload = json.dumps(rule_set, sort_keys=True)
    digest = hashlib.sha256(payload.encode()).hexdigest()
    path = geo_rules_dir() / f"{digest[:32]}.json"
    if not path.exists():
        path.parent.mkdir(parents=True, exist_ok=True)
        storage.write_json(path, rule_set)
    return path, digest


def geo_snapshot_path(snapshot):
    name = (snapshot or {}).get("file")
    if isinstance(name, str) and GEO_RULE_FILE_RE.fullmatch(name):
        path = geo_rules_dir() / name
        return path if path.exists() else None
    return None


def prune_geo_rule_sets(settings):
    directory = geo_rules_dir()
    if not directory.is_dir():
        return
    used = {snap.get("file") for snap in (settings.get("geo_snapshots") or {}).values()}
    now = time.time()
    for path in directory.glob("*.json"):
        try:
            if path.name not in used and now - path.stat().st_mtime > GEO_RULE_PRUNE_AGE:
                path.unlink()
        except OSError:
            pass


def download_geo_snapshot(item, sources=None):
    """Fetch one policy list entry, store it as a local sing-box rule set, return its metadata."""
    if sources is None:
        sources = storage.get_settings().get("geo_sources") or {}
    source = geo_snapshot_source(item, sources)
    if source == "json":
        rule_set = fetch_geo_json(item)
    else:
        kind, name = geo_category(item)
        try:
            rule_set = read_dat_category(fetch_geo_dat(kind, source), kind, name)
        except ValueError as exc:
            raise ValueError(f"{kind}:{name}: {exc}") from exc
    path, digest = write_geo_rule_set(rule_set)
    return {"source": source, "updated_at": storage.utc_now(), "sha256": digest, "file": path.name,
            **rule_set_counts(rule_set)}


def stale_geo_snapshots(items, snapshots, sources):
    """Policy list entries without a stored rule set, or with one taken from another source."""
    return [item for item in items
            if item not in snapshots or snapshots[item].get("source", "json") != geo_snapshot_source(item, sources)
            or geo_snapshot_path(snapshots[item]) is None]


def refresh_geo_sources():
    """Re-download every list used by a routing policy; keep old data on failure."""
    with storage.LOCK:
        settings = storage.get_settings()
        urls = policy_geo_urls(settings)
        sources = settings.get("geo_sources") or {}
    for kind, url in sources.items():
        if any(geo_snapshot_source(item, sources) == url for item in urls):
            try:
                fetch_geo_dat(kind, url, force=True)
            except ValueError as exc:
                print(f"[web] {kind}.dat update failed ({exc}); using the cached copy", flush=True)
    fresh = {}
    for url in urls:
        try:
            fresh[url] = download_geo_snapshot(url, sources)
        except ValueError:
            print(f"[web] Geo update failed for {geo_label(url)}; keeping the previous list", flush=True)
    with storage.LOCK:
        settings = storage.get_settings()
        used = set(policy_geo_urls(settings))
        snapshots = {url: snap for url, snap in settings.get("geo_snapshots", {}).items() if url in used}
        changed = len(snapshots) != len(settings.get("geo_snapshots", {}))
        current_sources = settings.get("geo_sources") or {}
        for url, snapshot in fresh.items():
            old = snapshots.get(url, {})
            if (url in used and snapshot["source"] == geo_snapshot_source(url, current_sources)
                    and (old.get("sha256"), old.get("source", "json")) != (snapshot["sha256"], snapshot["source"])):
                snapshots[url] = snapshot
                changed = True
        if changed:
            previous = copy.deepcopy(storage.get_settings())
            settings["geo_snapshots"] = snapshots
            # Updated lists are new files; restart sing-box on them (rolls back on failure).
            routing.apply_routing(settings, previous)
            prune_geo_rule_sets(settings)
            print("[web] Geo lists updated and applied", flush=True)


def geo_refresh_worker(stop_event=None):
    delay = 60  # first check soon after start, then daily
    while not (stop_event.wait(delay) if stop_event else time.sleep(delay)):
        delay = GEO_REFRESH_INTERVAL
        try:
            refresh_geo_sources()
        except (ValueError, OSError, storage.StateError):
            print("[web] Geo update failed; keeping the previous lists", flush=True)
