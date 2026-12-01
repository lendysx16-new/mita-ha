"""Outbounds bound to a provider subscription (Clash, Xray and sing-box formats)."""
import copy
import hashlib
import ipaddress
import json
import re
import socket
import ssl
import time
import urllib.error
import urllib.parse
import urllib.request
from datetime import datetime, timezone
from http.client import HTTPException, HTTPSConnection

try:
    import yaml
except ImportError:
    yaml = None

from . import outbounds, routing, storage


SUBSCRIPTION_MAX_BYTES = 2 * 1024 * 1024
SUBSCRIPTION_MAX_SERVERS = 512
SUBSCRIPTION_MAX_GROUP_LINKS = 8192


def public_subscription_address(host, port):
    addresses = socket.getaddrinfo(host, port, type=socket.SOCK_STREAM)
    if not addresses:
        raise ValueError("subscription host has no public address")
    for address in addresses:
        ip = ipaddress.ip_address(address[4][0])
        ip = getattr(ip, "ipv4_mapped", None) or ip
        if (not ip.is_global or ip.is_multicast or
                (ip.version == 6 and (ip not in ipaddress.ip_network("2000::/3") or ip.sixtofour or ip.teredo))):
            raise ValueError("subscription URL must resolve only to public addresses")
    return addresses[0][4][0]


class SubscriptionHTTPSConnection(HTTPSConnection):
    def connect(self):
        # Pin the checked address while retaining TLS validation for the URL's host.
        address = public_subscription_address(self.host, self.port)
        sock = socket.create_connection((address, self.port), self.timeout)
        try:
            self.sock = ssl.create_default_context().wrap_socket(sock, server_hostname=self.host)
        except Exception:
            sock.close()
            raise


SUBSCRIPTION_HEADER_LIMIT = 4096
SUBSCRIPTION_RESERVED_HEADERS = {
    "host", "connection", "proxy-connection", "keep-alive", "proxy-authenticate",
    "proxy-authorization", "transfer-encoding", "te", "trailer", "upgrade",
    "content-length", "accept-encoding", "expect",
}


def parse_subscription_headers(text):
    if not isinstance(text, str) or len(text) > SUBSCRIPTION_HEADER_LIMIT:
        raise ValueError("subscription headers must be text up to 4096 characters")
    headers = {}
    for number, line in enumerate(text.replace("\r\n", "\n").split("\n"), 1):
        if not line.strip(" \t"):
            continue
        name, separator, value = line.partition(":")
        if not separator or not re.fullmatch(r"[!#$%&'*+.^_`|~0-9A-Za-z-]+", name):
            raise ValueError(f"invalid subscription header name on line {number}")
        name = name.lower()
        if name in SUBSCRIPTION_RESERVED_HEADERS:
            raise ValueError(f"subscription header on line {number} is managed by Mita")
        if name in headers:
            raise ValueError(f"duplicate subscription header on line {number}")
        value = value.strip(" \t")
        if any(ord(char) < 32 or 127 <= ord(char) < 160 or ord(char) > 255 for char in value):
            raise ValueError(f"invalid subscription header value on line {number}")
        headers[name] = value
    if len(headers) > 32:
        raise ValueError("provide at most 32 subscription headers")
    return headers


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
    request_headers = {"accept-encoding": "identity", "user-agent": "Mita-Outbound"}
    custom_headers = headers or {}
    previous_origin = None
    deadline = time.monotonic() + 15
    for _ in range(4):
        parsed, host, port = subscription_url_parts(url)
        origin = (host, port)
        if previous_origin is not None and origin != previous_origin:
            custom_headers = {}
        previous_origin = origin
        target = parsed.path or "/"
        if parsed.query:
            target += "?" + parsed.query
        timeout = deadline - time.monotonic()
        if timeout <= 0:
            raise ValueError("subscription request timed out")
        connection = SubscriptionHTTPSConnection(host, port, timeout=min(5, timeout))
        try:
            connection.request("GET", target, headers={**request_headers, **custom_headers})
            response = connection.getresponse()
            if response.status in (301, 302, 303, 307, 308):
                location = response.getheader("Location")
                if not location or len(location) > 4096:
                    raise ValueError("invalid subscription redirect")
                url = urllib.parse.urljoin(url, location)
                continue
            if response.status != 200:
                raise ValueError(f"subscription endpoint returned HTTP {response.status}")
            payload = bytearray()
            while len(payload) <= SUBSCRIPTION_MAX_BYTES:
                if time.monotonic() >= deadline:
                    raise ValueError("subscription request timed out")
                block = response.read1(min(65536, SUBSCRIPTION_MAX_BYTES + 1 - len(payload)))
                if not block:
                    return payload.decode("utf-8-sig")
                payload.extend(block)
        except (OSError, HTTPException, UnicodeError) as exc:
            raise ValueError("could not read the HTTPS subscription") from exc
        finally:
            connection.close()
        raise ValueError("subscription response exceeds 2 MiB")
    raise ValueError("too many subscription redirects")


def clash_outbound(proxy):
    protocol = {"ss": "shadowsocks", "socks5": "socks"}.get(proxy.get("type"), proxy.get("type"))
    if protocol not in {"vless", "vmess", "trojan", "shadowsocks", "hysteria2", "tuic", "socks", "http", "mieru"}:
        raise ValueError("unsupported Clash proxy")
    if any(proxy.get(field) for field in ("plugin", "dialer-proxy", "smux", "shadow-tls", "ech-opts")):
        raise ValueError("unsupported Clash proxy options")
    port = proxy.get("port")
    if isinstance(port, str) and port.isascii() and port.isdecimal() and len(port) <= 5:
        port = int(port)
    outbound = {"type": protocol, "server": proxy.get("server"), "server_port": port}
    for key in ("uuid", "password", "username", "flow"):
        if key in proxy:
            outbound[key] = proxy[key]
    if protocol == "mieru":
        for key in ("transport", "multiplexing"):
            if key in proxy:
                outbound[key] = proxy[key]
        if proxy.get("port-range"):
            ranges = proxy["port-range"]
            outbound["server_ports"] = ranges if isinstance(ranges, list) else [ranges]
        if proxy.get("traffic-pattern"):
            outbound["traffic_pattern"] = proxy["traffic-pattern"]
        if port is None:
            outbound.pop("server_port")
        return outbound
    if protocol == "vmess":
        outbound.update(security=proxy.get("cipher") or "auto", alter_id=proxy.get("alterId", 0))
    elif protocol == "shadowsocks":
        outbound["method"] = proxy.get("cipher")
    elif protocol == "socks":
        outbound["version"] = "5"
    elif protocol == "tuic":
        for key in ("congestion-controller", "udp-relay-mode"):
            if key in proxy:
                outbound[key.replace("-", "_").replace("controller", "control")] = proxy[key]
    if proxy.get("encryption") not in (None, "", "none"):
        if protocol != "vless" or not isinstance(proxy["encryption"], str):
            raise ValueError("unsupported Clash encryption setting")
        outbound["encryption"] = proxy["encryption"]
    if proxy.get("obfs"):
        if protocol != "hysteria2" or proxy["obfs"] != "salamander":
            raise ValueError("unsupported Clash obfuscation")
        outbound["obfs"] = {"type": "salamander", "password": proxy.get("obfs-password", "")}

    reality = proxy.get("reality-opts") or {}
    alpn = proxy.get("alpn") or []
    tls = outbounds._link_tls({
        "security": "reality" if reality else "tls" if (
            proxy.get("tls") or protocol in {"trojan", "hysteria2", "tuic"}
        ) else "none",
        "sni": proxy.get("servername") or proxy.get("sni"),
        "allowInsecure": proxy.get("skip-cert-verify"),
        "fp": proxy.get("client-fingerprint") if protocol != "hysteria2" else None,
        "alpn": ",".join(alpn) if isinstance(alpn, list) else alpn,
        "pbk": reality.get("public-key"),
        "sid": reality.get("short-id"),
        **({"support-x25519mlkem768": reality["support-x25519mlkem768"]}
           if "support-x25519mlkem768" in reality else {}),
    }, False)
    if tls:
        outbound["tls"] = tls
    network = proxy.get("network") or "tcp"
    if network in ("xhttp", "splithttp"):
        outbound["transport"] = outbounds.xhttp_transport(proxy.get("xhttp-opts") or {})
        return outbound
    if network not in ("tcp", "ws", "grpc", "httpupgrade"):
        raise ValueError("unsupported Clash transport")
    ws = proxy.get("ws-opts") or {}
    grpc = proxy.get("grpc-opts") or {}
    upgrade = proxy.get("http-upgrade-opts") or {}
    transport = outbounds._link_transport({
        "type": network,
        "path": ws.get("path") if network == "ws" else upgrade.get("path"),
        "serviceName": grpc.get("grpc-service-name", ""),
        "host": upgrade.get("host"),
    })
    if transport:
        if network == "ws":
            for src, dst in (("headers", "headers"), ("max-early-data", "max_early_data"),
                             ("early-data-header-name", "early_data_header_name")):
                if src in ws:
                    transport[dst] = ws[src]
        outbound["transport"] = transport
    return outbound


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
    pending = [outbound]
    while pending:
        value = pending.pop()
        if isinstance(value, dict):
            for name, item in value.items():
                if isinstance(name, str) and name.endswith(("_path", "_directory", "_file")) and item:
                    raise ValueError("subscription outbounds cannot reference local files")
                pending.append(item)
        elif isinstance(value, list):
            pending.extend(value)


def xray_stream(outbound, stream):
    security = stream.get("security") or "none"
    options = stream.get(f"{security}Settings") or {}
    if any(value for key, value in options.items() if key.startswith("pinnedPeerCert") or key == "certificates"):
        raise ValueError("unsupported Xray certificate options")
    tls = outbounds._link_tls({
        "security": security,
        "sni": options.get("serverName"),
        "allowInsecure": options.get("allowInsecure"),
        "alpn": ",".join(options.get("alpn") or []),
        "fp": options.get("fingerprint") if outbound["type"] != "hysteria2" else None,
        "pbk": options.get("publicKey") or options.get("password"),
        "sid": options.get("shortId"),
    }, outbound["type"] == "hysteria2")
    if tls:
        outbound["tls"] = tls
    network = stream.get("network") or "tcp"
    if network == "hysteria" and outbound["type"] == "hysteria2":
        if not tls:
            raise ValueError("Hysteria2 requires TLS")
        return
    if network in ("raw", "tcp"):
        options = stream.get("rawSettings") or stream.get("tcpSettings") or {}
        if (options.get("header") or {}).get("type") not in (None, "", "none"):
            raise ValueError("unsupported Xray TCP header")
        return
    if network in ("xhttp", "splithttp"):
        options = stream.get("xhttpSettings") or stream.get("splithttpSettings") or {}
        outbound["transport"] = outbounds.xhttp_transport({
            **(options.get("extra") or {}), **{key: val for key, val in options.items() if key != "extra"},
        })
        return
    if network not in ("ws", "grpc", "httpupgrade"):
        raise ValueError("unsupported Xray transport")
    options = stream.get(f"{network}Settings") or {}
    if network == "grpc" and (options.get("multiMode") or options.get("authority")):
        raise ValueError("unsupported Xray gRPC multiMode or authority")
    transport = outbounds._link_transport({
        "type": network, "serviceName": options.get("serviceName"),
        "path": options.get("path"), "host": options.get("host"),
    })
    if network == "ws" and options.get("headers"):
        transport["headers"] = {**transport.get("headers", {}), **options["headers"]}
    outbound["transport"] = transport


def xray_outbounds(proxy):
    protocol = proxy.get("protocol")
    settings = proxy.get("settings") or {}
    stream = proxy.get("streamSettings") or {}
    if proxy.get("proxySettings") or (stream.get("sockopt") or {}).get("dialerProxy"):
        raise ValueError("chained Xray outbounds are unsupported")
    mask = stream.get("finalmask") or {}
    udp_masks = (mask.get("udp") or []) + ((mask.get("quicParams") or {}).get("udp") or [])
    if mask.get("tcp") or (udp_masks and protocol != "hysteria"):
        raise ValueError("unsupported Xray packet mask")
    if protocol == "hysteria":
        hysteria = stream.get("hysteriaSettings") or {}
        if (hysteria.get("version") or settings.get("version")) != 2:
            raise ValueError("unsupported Xray Hysteria version")
        outbound = {"type": "hysteria2", "password": hysteria.get("auth")}
        if udp_masks:
            if len(udp_masks) != 1 or udp_masks[0].get("type") != "salamander":
                raise ValueError("unsupported Xray Hysteria2 packet mask")
            password = (udp_masks[0].get("settings") or {}).get("password")
            if not isinstance(password, str) or not password:
                raise ValueError("Xray Salamander requires a password")
            outbound["obfs"] = {"type": "salamander", "password": password}
        endpoints = [(settings, outbound)]
    elif protocol in ("vless", "vmess"):
        endpoints = (
            (server, {"type": protocol, "uuid": user.get("id"), **(
                {key: user[key] for key in ("flow", "encryption") if user.get(key) and user[key] != "none"}
                if protocol == "vless" else
                {"security": user.get("security") or "auto", "alter_id": user.get("alterId", 0)}
            )})
            for server in settings.get("vnext", []) for user in server.get("users", [])
        )
    elif protocol in ("trojan", "shadowsocks"):
        endpoints = (
            (server, {"type": protocol, "password": server.get("password"),
                      **({"method": server.get("method")} if protocol == "shadowsocks" else {})})
            for server in settings.get("servers", [])
        )
    else:
        raise ValueError("unsupported Xray outbound")
    for server, outbound in endpoints:
        outbound.update(server=server.get("address"), server_port=server.get("port"))
        xray_stream(outbound, stream)
        yield outbound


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
    """Return concrete servers and membership of groups defined in the subscription."""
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
            # The selector keeps hashing the raw name, so bindings saved earlier still match.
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
        return True  # Populate names for subscriptions stored before this field existed.
    try:
        # utc_now() writes "...Z"; fromisoformat only accepts "Z" from Python 3.11.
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
            except (ValueError, OSError, HTTPException):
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
                continue  # The administrator changed or removed this outbound during the fetch.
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
