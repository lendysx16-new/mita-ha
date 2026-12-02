import copy
import hashlib
import json
import re
import time
import urllib.parse
from datetime import datetime, timezone

try:
    import yaml
except ImportError:
    yaml = None

from . import helper, outbounds, routing, storage


SUBSCRIPTION_MAX_BYTES = 2 * 1024 * 1024
SUBSCRIPTION_MAX_SERVERS = 512
SUBSCRIPTION_MAX_GROUP_LINKS = 8192


def parse_subscription_headers(text):
    return helper.run("subscription-parse-headers", {"text": text})


def subscription_url_parts(url):
    if not isinstance(url, str) or len(url) > 4096:
        raise ValueError("enter an HTTPS subscription URL")
    if any(ord(char) <= 32 or ord(char) == 127 for char in url):
        raise ValueError("enter an HTTPS subscription URL without spaces")
    try:
        parsed = urllib.parse.urlsplit(url)
        port = parsed.port if parsed.port is not None else 443
        host = parsed.hostname
    except ValueError as exc:
        raise ValueError("invalid subscription URL") from exc
    if (parsed.scheme != "https" or not host or parsed.username is not None
            or parsed.fragment or "%" in host or not 1 <= port <= 65535):
        raise ValueError("enter an HTTPS subscription URL without embedded credentials or fragment")
    return parsed, host, port


def fetch_outbound_subscription(url, headers=None):
    subscription_url_parts(url)
    return helper.run("subscription-fetch", {"url": url, "headers": headers or {}})


def clash_outbound(proxy):
    return helper.run("subscription-clash-outbound", {"proxy": proxy})


def read_clash_subscription(text):
    if yaml is None:
        raise ValueError("Clash subscription import requires PyYAML")
    try:
        if any(isinstance(token, (yaml.tokens.AnchorToken, yaml.tokens.AliasToken)) for token in yaml.scan(text)):
            raise ValueError("Clash subscription cannot use YAML aliases")
        return yaml.safe_load(text)
    except (yaml.YAMLError, RecursionError) as exc:
        raise ValueError("Clash subscription YAML is invalid") from exc


def validate_subscription_outbound(outbound):
    helper.run("subscription-validate-outbound", {"outbound": outbound})


def xray_outbounds(proxy):
    return iter(helper.run("subscription-xray-outbounds", {"proxy": proxy}))


def xray_subscription_entries(profiles):
    entries = []
    for profile in profiles:
        if not isinstance(profile, dict) or not isinstance(profile.get("outbounds"), list):
            entries.append(profile)
            continue
        name = profile.get("remarks") or profile.get("remark")
        proxies = [
            proxy for proxy in profile["outbounds"]
            if not isinstance(proxy, dict) or proxy.get("protocol") not in ("freedom", "blackhole", "dns")
        ]
        for proxy in proxies:
            try:
                tag = proxy.get("tag")
                label = name or tag
                if name and tag and len(proxies) > 1:
                    label = f"{name} · {tag}"
                start = len(entries)
                for outbound in xray_outbounds(proxy):
                    entries.append({**outbound, "tag": label})
                    if len(entries) > SUBSCRIPTION_MAX_SERVERS:
                        break
                if len(entries) == start:
                    entries.append(None)
                elif len(entries) - start > 1:
                    for number, outbound in enumerate(entries[start:], 1):
                        outbound["tag"] = f"{label or outbound['server']} · {number}"
            except (ValueError, TypeError, AttributeError, LookupError):
                entries.append(None)
            if len(entries) > SUBSCRIPTION_MAX_SERVERS:
                raise ValueError("subscription exceeds the limit of 512 servers or groups")
    return entries


def parse_subscription_servers(text):
    text = text.strip()
    try:
        value = json.loads(text)
    except (ValueError, RecursionError):
        value = None
    if value is None and re.search(r"(?m)^proxies\s*:", text):
        value = read_clash_subscription(text)
    clash = isinstance(value, dict) and "proxies" in value
    profiles = value if isinstance(value, list) else [value]
    xray = not clash and any(
        isinstance(profile, dict) and isinstance(profile.get("outbounds"), list) and any(
            isinstance(proxy, dict) and "protocol" in proxy for proxy in profile["outbounds"]
        ) for profile in profiles
    )
    if xray:
        if len(profiles) > SUBSCRIPTION_MAX_SERVERS:
            raise ValueError("subscription exceeds the limit of 512 profiles")
        entries, groups = xray_subscription_entries(profiles), []
    elif isinstance(value, dict):
        entries = value.get("proxies") if clash else value.get("outbounds", [])
        groups = value.get("proxy-groups", []) if clash else [
            item for item in (entries if isinstance(entries, list) else []) if isinstance(item, dict)
            and item.get("type") in ("selector", "urltest", "fallback")
        ]
        if not clash and isinstance(entries, list) and isinstance(value.get("endpoints"), list):
            entries = entries + value["endpoints"]
    elif isinstance(value, list):
        entries, groups = value, []
    else:
        if "://" not in text:
            try:
                text = outbounds._b64decode(text)
            except ValueError as exc:
                raise ValueError("unsupported subscription format") from exc
        entries, groups = text.splitlines(), []
    if not isinstance(entries, list) or not isinstance(groups, list):
        raise ValueError("subscription must contain a server list")
    if len(entries) > SUBSCRIPTION_MAX_SERVERS or len(groups) > SUBSCRIPTION_MAX_SERVERS:
        raise ValueError("subscription exceeds the limit of 512 servers or groups")

    members = {}
    for group in groups:
        if not isinstance(group, dict):
            continue
        label = group.get("name" if clash else "tag")
        children = group.get("proxies" if clash else "outbounds")
        if isinstance(label, str) and label and isinstance(children, list):
            members[label] = {child for child in children[:SUBSCRIPTION_MAX_SERVERS] if isinstance(child, str)}

    if sum(map(len, members.values())) > SUBSCRIPTION_MAX_GROUP_LINKS:
        raise ValueError("subscription contains too many group links")

    def expand_group(name):
        expanded, pending = set(), [name]
        while pending:
            child = pending.pop()
            if child not in expanded:
                expanded.add(child)
                pending.extend(members.get(child, ()))
        return expanded

    group_names = list(members)
    group_servers = [expand_group(name) for name in group_names]
    servers, skipped = [], 0
    for entry in entries:
        if isinstance(entry, dict) and entry.get("type") in ("selector", "urltest", "fallback", "direct", "block", "dns"):
            continue
        if isinstance(entry, str) and (not entry.strip() or entry.lstrip().startswith("#")):
            continue
        try:
            if clash:
                if not isinstance(entry, dict):
                    raise ValueError()
                name = entry.get("name")
                outbound = clash_outbound(entry)
                outbounds.validate_sing_box_outbound(outbound)
            else:
                outbound, name = outbounds.parse_outbound_config(entry)
                if isinstance(entry, dict):
                    name = entry.get("tag")
            validate_subscription_outbound(outbound)
        except (ValueError, TypeError, AttributeError, OverflowError, RecursionError):
            skipped += 1
            continue
        name = name if isinstance(name, str) and name.strip() else outbound.get("server") or outbound["type"]
        servers.append({
            "name": outbounds.display_name(name, 160) or outbound.get("server") or outbound["type"],
            "selector": hashlib.sha256(json.dumps([name, outbound["type"]]).encode()).hexdigest(),
            "groups": [index for index, children in enumerate(group_servers) if name in children],
            "config": outbound,
        })
    if not servers:
        raise ValueError("subscription contains no supported concrete servers")
    return {"servers": servers, "groups": [outbounds.display_name(name, 160) or name[:160] for name in group_names],
            "skipped": skipped}


SUBSCRIPTION_REFRESH_INTERVAL = 24 * 60 * 60
SUBSCRIPTION_RETRY_INTERVAL = 60 * 60


def subscription_binding(value):
    if not isinstance(value, dict):
        raise ValueError("invalid subscription selection")
    url = value.get("url")
    subscription_url_parts(url)
    selector = value.get("selector")
    if not isinstance(selector, str) or not re.fullmatch(r"[a-f0-9]{64}", selector):
        raise ValueError("choose a server from the subscription first")
    headers = value.get("headers", "")
    parse_subscription_headers(headers)
    refresh = value.get("refresh", True)
    if type(refresh) is not bool:
        raise ValueError("subscription refresh must be enabled or disabled")
    binding = {"url": url, "headers": headers, "selector": selector, "refresh": refresh,
               "checked_at": storage.utc_now(), "error": ""}
    server_name = value.get("server_name")
    if server_name is not None:
        if (not isinstance(server_name, str) or not 1 <= len(server_name) <= 160
                or server_name != server_name.strip() or not outbounds.is_display_text(server_name)):
            raise ValueError("subscription server name must be printable and at most 160 characters")
        binding["server_name"] = server_name
    return binding


def selected_subscription_server(result, binding, current):
    candidates = [server for server in result["servers"] if server["selector"] == binding["selector"]]
    if not candidates:
        raise ValueError("Selected server was not found in the subscription")
    if len(candidates) == 1:
        return candidates[0]
    matching_config = [server for server in candidates if server["config"] == current]
    if matching_config:
        return matching_config[0]
    endpoint = (current.get("server"), current.get("server_port"), current.get("peers"))
    matching = [
        server for server in candidates
        if (server["config"].get("server"), server["config"].get("server_port"),
            server["config"].get("peers")) == endpoint
    ]
    if len(matching) == 1:
        return matching[0]
    raise ValueError("Several subscription servers have the same name and protocol")


def selected_subscription_config(result, binding, current):
    return selected_subscription_server(result, binding, current)["config"]


def subscription_refresh_due(binding, now):
    if not binding.get("refresh", True):
        return False
    if not binding.get("server_name") and not binding.get("error"):
        return True
    try:
        checked = datetime.fromisoformat(str(binding["checked_at"]).replace("Z", "+00:00"))
        elapsed = now.timestamp() - checked.timestamp()
    except (ValueError, TypeError, KeyError, OverflowError):
        return True
    delay = SUBSCRIPTION_RETRY_INTERVAL if binding.get("error") else SUBSCRIPTION_REFRESH_INTERVAL
    return elapsed >= delay


def refresh_outbound_subscriptions(stop_event=None):
    now = datetime.now(timezone.utc)
    with storage.LOCK:
        pending = [entry for entry in outbounds.outbound_entries(storage.get_settings())
                   if entry.get("subscription") and subscription_refresh_due(entry["subscription"], now)]
    previews = {}
    results = {}
    for entry in pending:
        if stop_event is not None and stop_event.is_set():
            return
        binding = entry["subscription"]
        source = (binding["url"], binding["headers"])
        if source not in previews:
            try:
                previews[source] = parse_subscription_servers(
                    fetch_outbound_subscription(source[0], parse_subscription_headers(source[1]))
                )
            except (ValueError, OSError):
                previews[source] = None
        result = previews[source]
        if result is None:
            results[entry["name"]] = (entry, None, "Could not load the subscription")
            continue
        try:
            results[entry["name"]] = (entry, selected_subscription_server(result, binding, entry["outbound"]), "")
        except ValueError as exc:
            results[entry["name"]] = (entry, None, str(exc))

    if not results or (stop_event is not None and stop_event.is_set()):
        return
    with storage.LOCK:
        if stop_event is not None and stop_event.is_set():
            return
        previous = storage.get_settings()
        updated = copy.deepcopy(previous)
        changed = False
        checked_at = storage.utc_now()
        for candidate in outbounds.outbound_entries(updated):
            result = results.get(candidate["name"])
            if result is None or result[0] != candidate:
                continue
            _, server, error = result
            candidate["subscription"].update(error=error, checked_at=checked_at)
            if server is not None:
                candidate["subscription"]["server_name"] = server["name"]
            if server is not None and server["config"] != candidate["outbound"]:
                candidate["outbound"] = server["config"]
                changed = True
        if changed:
            try:
                routing.apply_routing(updated, previous)
                return
            except (ValueError, OSError, storage.StateError):
                for candidate, old in zip(outbounds.outbound_entries(updated), outbounds.outbound_entries(previous)):
                    if candidate["outbound"] != old["outbound"]:
                        candidate["outbound"] = old["outbound"]
                        candidate["subscription"]["error"] = "Could not apply the updated server configuration"
        if updated != previous:
            storage.write_json(storage.SETTINGS_PATH, updated)


def subscription_refresh_worker(stop_event):
    delay = 30
    while not stop_event.wait(delay):
        try:
            refresh_outbound_subscriptions(stop_event)
        except (KeyError, TypeError, ValueError, OSError, storage.StateError):
            print("[web] outbound subscription refresh could not finish", flush=True)
        delay = 5 * 60
