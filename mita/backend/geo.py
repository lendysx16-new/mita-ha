"""Geo lists for routing rules: JSON rule sets and geosite/geoip .dat files."""
import copy
import re
import time

from . import helper, routing, storage


GEO_REFRESH_INTERVAL = 24 * 60 * 60
GEO_CATEGORY_URL = "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/sing/geo/{kind}/{name}.json"
GEO_KINDS = ("geosite", "geoip")
GEO_RULE_FILE_RE = re.compile(r"[0-9a-f]{32}\.json")
GEO_RULE_PRUNE_AGE = 60 * 60


def geo_label(url):
    for kind in GEO_KINDS:
        prefix, suffix = GEO_CATEGORY_URL.format(kind=kind, name="\0").split("\0")
        if url.startswith(prefix) and url.endswith(suffix):
            return f"{kind}:{url[len(prefix):-len(suffix)]}"
    return url


def normalize_geo_urls(urls):
    return helper.run("geo-normalize-urls", {"urls": urls})


def normalize_geo_sources(value):
    return helper.run("geo-normalize-sources", {"sources": value})


def policy_geo_urls(settings):
    urls = []
    for rule in (settings.get("egress") or {}).get("rules", []):
        if isinstance(rule, dict) and isinstance(rule.get("geoUrls"), list):
            urls.extend(url for url in rule["geoUrls"] if isinstance(url, str))
    return list(dict.fromkeys(urls))


def geo_cache_dir():
    return storage.DATA_DIR / "geo-cache"


def geo_dat_status():
    status = {}
    for kind in GEO_KINDS:
        meta = storage.load_json(geo_cache_dir() / f"{kind}.json", {})
        if meta.get("url"):
            status[kind] = {"url": meta["url"], "downloaded_at": meta.get("downloaded_at"), "bytes": meta.get("bytes")}
    return status


def geo_rules_dir():
    return geo_cache_dir() / "rules"


def write_geo_rule_set(rule_set):
    stored = helper.run("geo-store", {"rule_set": rule_set, "data_dir": str(storage.DATA_DIR)})
    return geo_rules_dir() / stored["file"], stored["sha256"]


def rule_set_counts(source):
    return helper.run("geo-counts", {"rule_set": source})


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


def prefetch_geo_snapshots(body, current):
    if "egress" not in body and "geo_sources" not in body:
        return {}
    return helper.run("settings-prefetch", {"body": body, "settings": current, "data_dir": str(storage.DATA_DIR)})


def refresh_geo_sources():
    """Re-download every list used by a routing policy; keep old data on failure."""
    with storage.LOCK:
        settings = storage.get_settings()
    result = helper.run("geo-refresh", {"settings": settings, "data_dir": str(storage.DATA_DIR)})
    for line in result["log"]:
        print(line, flush=True)
    with storage.LOCK:
        settings = storage.get_settings()
        merged = helper.run("geo-merge", {"settings": settings, "fresh": result["fresh"]})
        if merged["changed"]:
            previous = copy.deepcopy(settings)
            settings["geo_snapshots"] = merged["snapshots"]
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
