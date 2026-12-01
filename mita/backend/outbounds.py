"""Outbound definitions: validation, share links and native awgm-box JSON."""
import base64
import json
import os
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path


SING_BOX_BINARY = Path("/usr/local/bin/awgm-box")
# Every outbound runs in one sing-box process. Each gets its own authenticated
# SOCKS5 inbound on loopback, starting at this port, which Mita uses as a proxy.
SING_BOX_FIRST_PORT = 1081
SING_BOX_MAX_OUTBOUNDS = 32
LEGACY_SING_BOX_NAME = "managed-sing-box"
OUTBOUND_ENDPOINT_TYPES = {"awg", "masque-client"}
OUTBOUND_TYPES = {
    "vless", "vmess", "trojan", "shadowsocks", "hysteria2", "hysteria", "tuic",
    "socks", "http", "mieru", "trusttunnel", *OUTBOUND_ENDPOINT_TYPES,
}
OUTBOUND_REQUIRED = {
    "vless": ("uuid",), "vmess": ("uuid",), "trojan": ("password",), "hysteria2": ("password",),
    "shadowsocks": ("method", "password"), "tuic": ("uuid",),
    "mieru": ("username", "password", "transport"), "awg": ("private_key",),
}
OUTBOUND_MAX_BYTES = 64 * 1024


def sing_box_available():
    return os.access(SING_BOX_BINARY, os.X_OK)


def validate_sing_box_outbound(outbound):
    if not isinstance(outbound, dict) or not isinstance(outbound.get("type"), str):
        raise ValueError("provide a share link or one sing-box outbound JSON object")
    protocol = outbound["type"]
    if protocol not in OUTBOUND_TYPES:
        raise ValueError("unsupported awgm-box outbound type")
    if "detour" in outbound:
        raise ValueError("chaining outbounds with detour is not supported")
    if protocol == "awg":
        if outbound.get("useIntegratedTun", False) is not False:
            raise ValueError("AmneziaWG must use the userspace network stack (useIntegratedTun: false)")
        if not outbound.get("address") or not isinstance(outbound.get("peers"), list) or not outbound["peers"]:
            raise ValueError("AmneziaWG requires local addresses and peers")
    else:
        server = outbound.get("server")
        if not isinstance(server, str) or not server.strip() or any(c.isspace() for c in server):
            raise ValueError("the outbound needs a server hostname or IP")
        port = outbound.get("server_port")
        if not (protocol == "mieru" and port in (None, 0) and outbound.get("server_ports")):
            if type(port) is not int or not 1 <= port <= 65535:
                raise ValueError("the outbound needs server_port between 1 and 65535")
    if protocol == "masque-client" and outbound.get("system", False) is not False:
        raise ValueError("MASQUE must use its userspace network stack")
    for key in OUTBOUND_REQUIRED.get(protocol, ()):
        if not isinstance(outbound.get(key), str) or not outbound[key].strip():
            raise ValueError(f"{protocol} outbound requires {key}")
    if protocol == "mieru" and outbound.get("transport") not in ("TCP", "UDP"):
        raise ValueError("Mieru transport must be TCP or UDP")
    if len(json.dumps(outbound)) > OUTBOUND_MAX_BYTES:
        raise ValueError("the outbound configuration is too large")


def _link_query(parsed):
    return {key: values[-1] for key, values in urllib.parse.parse_qs(parsed.query, keep_blank_values=True).items()}


def _link_truthy(value):
    return str(value or "").lower() in ("1", "true", "yes")


def _link_endpoint(parsed):
    try:
        port = parsed.port
    except ValueError as exc:
        raise ValueError("the link has an invalid port") from exc
    if not parsed.hostname or not port:
        raise ValueError("the link needs a server and a port")
    return parsed.hostname, port


def _reality_mlkem_flag(value):
    if isinstance(value, bool):
        return value
    if isinstance(value, str):
        text = value.strip().lower()
        if text in ("true", "1", "yes"):
            return True
        if text in ("false", "0", "no"):
            return False
    raise ValueError("REALITY X25519MLKEM768 flag must be true or false")


def _link_tls(query, enabled_by_default):
    security = query.get("security", "tls" if enabled_by_default else "none").lower()
    if security in ("", "none"):
        return None
    if security not in ("tls", "reality", "xtls"):
        raise ValueError(f"unsupported link security {security!r}")
    tls = {"enabled": True}
    server_name = query.get("sni") or query.get("peer") or query.get("servername")
    if server_name:
        tls["server_name"] = server_name
    if _link_truthy(query.get("allowInsecure") or query.get("insecure") or query.get("allow_insecure")):
        tls["insecure"] = True
    if query.get("alpn"):
        tls["alpn"] = [item for item in query["alpn"].split(",") if item]
    if query.get("fp"):
        tls["utls"] = {"enabled": True, "fingerprint": query["fp"]}
    if security == "reality":
        if not query.get("pbk"):
            raise ValueError("a REALITY link needs pbk (the public key)")
        tls["reality"] = {"enabled": True, "public_key": query["pbk"]}
        if query.get("sid"):
            tls["reality"]["short_id"] = query["sid"]
        for key in ("support-x25519mlkem768", "support_x25519mlkem768", "supportX25519MLKEM768"):
            if key in query:
                tls["reality"]["support_x25519mlkem768"] = _reality_mlkem_flag(query[key])
                break
        tls.setdefault("utls", {"enabled": True, "fingerprint": "chrome"})
    return tls


XHTTP_FIELDS = {
    "host": "host", "path": "path", "mode": "mode", "headers": "headers",
    "noGRPCHeader": "no_grpc_header", "noSSEHeader": "no_sse_header",
    "xPaddingBytes": "x_padding_bytes", "xPaddingObfsMode": "x_padding_obfs_mode",
    "xPaddingKey": "x_padding_key", "xPaddingHeader": "x_padding_header",
    "xPaddingPlacement": "x_padding_placement", "xPaddingMethod": "x_padding_method",
    "uplinkHTTPMethod": "uplink_http_method", "sessionPlacement": "session_placement",
    "sessionKey": "session_key", "seqPlacement": "seq_placement", "seqKey": "seq_key",
    "uplinkDataPlacement": "uplink_data_placement", "uplinkDataKey": "uplink_data_key",
    "uplinkChunkSize": "uplink_chunk_size", "scMaxEachPostBytes": "sc_max_each_post_bytes",
    "scMinPostsIntervalMs": "sc_min_posts_interval_ms", "scMaxBufferedPosts": "sc_max_buffered_posts",
    "scStreamUpServerSecs": "sc_stream_up_server_secs", "sessionIDTable": "session_id_table",
    "sessionIDLength": "session_id_length", "session-table": "session_id_table",
    "session-length": "session_id_length",
}
XHTTP_XMUX_FIELDS = {
    "maxConcurrency": "max_concurrency", "maxConnections": "max_connections",
    "cMaxReuseTimes": "c_max_reuse_times", "hMaxRequestTimes": "h_max_request_times",
    "hMaxReusableSecs": "h_max_reusable_secs", "hKeepAlivePeriod": "h_keep_alive_period",
}


def xhttp_options(options, fields, label):
    keys = {alias: target for source, target in fields.items()
            for alias in (source, target, target.replace("_", "-"))}
    if not isinstance(options, dict) or any(key not in keys for key in options):
        raise ValueError(f"unsupported {label} options; use native awgm-box JSON")
    return {keys[key]: value for key, value in options.items()}


def xhttp_transport(options):
    if not isinstance(options, dict):
        raise ValueError("XHTTP options must be an object")
    options = options.copy()
    xmux = options.pop("xmux", options.pop("reuse-settings", None))
    transport = {"type": "xhttp", **xhttp_options(options, XHTTP_FIELDS, "XHTTP")}
    if xmux is not None:
        transport["xmux"] = xhttp_options(xmux, XHTTP_XMUX_FIELDS, "XHTTP reuse")
    return transport


def _link_transport(query):
    kind = (query.get("type") or query.get("net") or "tcp").lower()
    host, path = query.get("host", ""), query.get("path", "")
    if kind in ("tcp", "raw", ""):
        return None
    if kind in ("xhttp", "splithttp"):
        extra = {}
        if query.get("extra"):
            try:
                extra = json.loads(query["extra"])
            except ValueError as exc:
                raise ValueError("XHTTP extra must be a JSON object") from exc
            if not isinstance(extra, dict):
                raise ValueError("XHTTP extra must be a JSON object")
        return xhttp_transport({**extra, **{key: query[key] for key in ("host", "path", "mode") if query.get(key)}})
    if kind == "ws":
        transport = {"type": "ws"}
        if path:
            transport["path"] = path
        if host:
            transport["headers"] = {"Host": host}
        return transport
    if kind == "grpc":
        return {"type": "grpc", "service_name": query.get("serviceName", "")}
    if kind in ("http", "h2", "httpupgrade"):
        transport = {"type": "httpupgrade" if kind == "httpupgrade" else "http"}
        if host:
            transport["host"] = host if kind == "httpupgrade" else [h for h in host.split(",") if h]
        if path:
            transport["path"] = path
        return transport
    raise ValueError(f"unsupported link transport {kind!r}")


def _b64decode(text):
    text = text.strip().replace("-", "+").replace("_", "/")
    return base64.b64decode(text + "=" * (-len(text) % 4)).decode("utf-8")


def parse_share_link(link):
    """Convert a common proxy share link into a sing-box outbound and a suggested name."""
    link = link.strip()
    scheme = link.split("://", 1)[0].lower() if "://" in link else ""
    if scheme == "vmess":
        try:
            data = json.loads(_b64decode(link[len("vmess://"):]))
        except (ValueError, UnicodeDecodeError) as exc:
            raise ValueError("the vmess link is not valid base64 JSON") from exc
        if not isinstance(data, dict):
            raise ValueError("the vmess link is not valid base64 JSON")
        try:
            port = int(data.get("port"))
        except (TypeError, ValueError) as exc:
            raise ValueError("the vmess link has an invalid port") from exc
        outbound = {"type": "vmess", "server": str(data.get("add", "")), "server_port": port,
                    "uuid": str(data.get("id", "")), "security": str(data.get("scy") or "auto"),
                    "alter_id": int(data.get("aid") or 0)}
        query = {"type": str(data.get("net", "tcp")), "host": str(data.get("host", "")),
                 "path": str(data.get("path", "")), "serviceName": str(data.get("path", "")),
                 "security": "tls" if data.get("tls") == "tls" else "none",
                 "sni": str(data.get("sni", "")), "alpn": str(data.get("alpn", "")), "fp": str(data.get("fp", ""))}
        tls, transport = _link_tls(query, False), _link_transport(query)
        if tls:
            outbound["tls"] = tls
        if transport:
            outbound["transport"] = transport
        return outbound, str(data.get("ps", ""))

    parsed = urllib.parse.urlsplit(link)
    name = urllib.parse.unquote(parsed.fragment)
    query = _link_query(parsed)
    user = urllib.parse.unquote(parsed.username or "")
    secret = urllib.parse.unquote(parsed.password or "")

    if scheme == "ss":
        if "@" not in parsed.netloc:  # legacy: ss://base64(method:password@host:port)
            try:
                decoded = _b64decode(parsed.netloc + parsed.path)
            except (ValueError, UnicodeDecodeError) as exc:
                raise ValueError("the ss link is not valid") from exc
            parsed = urllib.parse.urlsplit("ss://" + decoded)
            user, secret = urllib.parse.unquote(parsed.username or ""), urllib.parse.unquote(parsed.password or "")
        elif not secret:  # SIP002: userinfo is base64(method:password)
            try:
                user, _, secret = _b64decode(user).partition(":")
            except (ValueError, UnicodeDecodeError) as exc:
                raise ValueError("the ss link has invalid credentials") from exc
        if query.get("plugin"):
            raise ValueError("Shadowsocks plugins are not supported")
        server, port = _link_endpoint(parsed)
        return {"type": "shadowsocks", "server": server, "server_port": port,
                "method": user, "password": secret}, name

    if scheme not in ("hysteria2", "hy2", "vless", "trojan", "tuic", "socks", "socks5", "http", "https"):
        raise ValueError("paste a vless://, vmess://, trojan://, ss://, hysteria2://, tuic://, socks5:// or http:// link, or sing-box JSON")
    server, port = _link_endpoint(parsed)
    if scheme in ("hysteria2", "hy2"):
        # uTLS fingerprints describe TCP TLS; Hysteria uses QUIC TLS.
        query.pop("fp", None)
        outbound = {"type": "hysteria2", "server": server, "server_port": port,
                    "password": f"{user}:{secret}" if secret else user,
                    "tls": _link_tls(dict(query, security="tls"), True)}
        if query.get("obfs"):
            if query["obfs"] != "salamander":
                raise ValueError("only salamander obfuscation is supported")
            outbound["obfs"] = {"type": "salamander", "password": query.get("obfs-password", "")}
        for key, field in (("upmbps", "up_mbps"), ("downmbps", "down_mbps")):
            if query.get(key, "").isdigit():
                outbound[field] = int(query[key])
        return outbound, name
    if scheme == "vless":
        outbound = {"type": "vless", "server": server, "server_port": port, "uuid": user}
        if query.get("flow"):
            outbound["flow"] = query["flow"]
        if query.get("encryption") not in (None, "", "none"):
            outbound["encryption"] = query["encryption"]
    elif scheme == "trojan":
        outbound = {"type": "trojan", "server": server, "server_port": port, "password": user}
    elif scheme == "tuic":
        outbound = {"type": "tuic", "server": server, "server_port": port, "uuid": user, "password": secret,
                    "tls": _link_tls(dict(query, security="tls"), True)}
        if query.get("congestion_control"):
            outbound["congestion_control"] = query["congestion_control"]
        if query.get("udp_relay_mode"):
            outbound["udp_relay_mode"] = query["udp_relay_mode"]
        return outbound, name
    elif scheme in ("socks", "socks5", "http", "https"):
        outbound = {"type": "http" if scheme.startswith("http") else "socks", "server": server, "server_port": port}
        if scheme.startswith("socks"):
            outbound["version"] = "5"
        if user:
            outbound["username"] = user
            outbound["password"] = secret
        if scheme == "https":
            outbound["tls"] = {"enabled": True}
        return outbound, name
    else:
        raise ValueError("paste a vless://, vmess://, trojan://, ss://, hysteria2://, tuic://, socks5:// or http:// link, or sing-box JSON")
    tls = _link_tls(query, scheme == "trojan")
    if tls:
        outbound["tls"] = tls
    transport = _link_transport(query)
    if transport:
        outbound["transport"] = transport
    return outbound, name


def parse_outbound_config(value):
    """Accept a share link, sing-box JSON text, or a JSON object. Returns (outbound, suggested name)."""
    suggested = ""
    if isinstance(value, str):
        text = value.strip()
        if len(text) > OUTBOUND_MAX_BYTES:
            raise ValueError("the outbound configuration is too large")
        if text.startswith("{"):
            try:
                value = json.loads(text)
            except ValueError as exc:
                raise ValueError("the outbound JSON is not valid") from exc
        else:
            value, suggested = parse_share_link(text)
    if not isinstance(value, dict):
        raise ValueError("provide a share link or one sing-box outbound JSON object")
    outbound = {key: item for key, item in value.items() if key != "tag"}
    if outbound.get("type") in ("awg", "amneziawg"):
        outbound["type"] = "awg"
        outbound.setdefault("useIntegratedTun", False)
    validate_sing_box_outbound(outbound)
    return outbound, suggested


def outbound_entries(settings):
    return settings.get("outbounds") or []


# ZWNJ/ZWJ are not "printable" to Python, but emoji sequences (🏴‍☠️, 👨‍💻) and some scripts need them.
DISPLAY_JOINERS = frozenset("\u200c\u200d")


def is_display_text(value):
    return all(char.isprintable() or char in DISPLAY_JOINERS for char in value)


def display_name(value, limit):
    """A provider's node name as shown and stored: one line, no control characters, trimmed."""
    text = "".join(char if is_display_text(char) else " " for char in value)
    return " ".join(text.split())[:limit].strip()


def valid_outbound_name(name):
    """Provider node names are display names, not restricted account usernames."""
    return (isinstance(name, str) and 1 <= len(name) <= 64 and name == name.strip()
            and is_display_text(name))


def allocate_outbound_port(entries):
    used = {entry["port"] for entry in entries}
    port = SING_BOX_FIRST_PORT
    while port in used:
        port += 1
    return port
