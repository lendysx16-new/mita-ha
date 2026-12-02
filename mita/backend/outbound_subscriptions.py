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


def parse_subscription_servers(text):
    text = text.strip()
    decoded = None
    if re.search(r"(?m)^proxies\s*:", text):
        try:
            value = json.loads(text)
        except (ValueError, RecursionError):
            value = None
        if value is None:
            decoded = read_clash_subscription(text)
    return helper.run("subscription-parse", {"text": text, "decoded": decoded})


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
    return helper.run("subscription-select-server", {"result": result, "binding": binding, "current": current})


def selected_subscription_config(result, binding, current):
    return selected_subscription_server(result, binding, current)["config"]


def subscription_refresh_due(binding, now):
    return helper.run("subscription-refresh-due", {"binding": binding, "now": now.timestamp()})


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
        plan = helper.run("subscription-refresh-plan", {
            "previous": previous, "checked": storage.utc_now(),
            "results": {name: {"entry": entry, "server": server, "error": error}
                        for name, (entry, server, error) in results.items()},
        })
        updated = plan["settings"]
        if plan["changed"]:
            try:
                routing.apply_routing(updated, previous)
                return
            except (ValueError, OSError, storage.StateError):
                updated = helper.run("subscription-refresh-rollback", {
                    "updated": updated, "previous": previous,
                })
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
