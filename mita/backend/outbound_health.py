"""Outbound health probes, outage confirmation and alerts."""
import os
import re
import secrets
import socket
import ssl
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from collections import deque

from . import notify, outbound_subscriptions, outbounds, routing, storage


# ---------- Outbound health ----------
# A probe goes through the outbound's own loopback SOCKS5 inbound, so it exercises
# the same path as real traffic: sing-box, the provider server, and the Internet.
DEFAULT_PROBE_URL = "https://www.gstatic.com/generate_204"
FALLBACK_PROBE_URL = "https://cp.cloudflare.com/generate_204"
PROBE_TIMEOUT = 8
HEALTH_INTERVAL = 5 * 60
HEALTH_DOWN_INTERVAL = 30
HEALTH_CONFIRM_RETRIES = 2
HEALTH_CONFIRM_DELAY = 5
OUTBOUND_HEALTH = {}  # name -> last probe result; in memory, refreshed in the background
SOCKS_REPLY_ERRORS = {
    1: "the outbound failed to connect", 2: "the connection was not allowed",
    3: "the network is unreachable through the outbound", 4: "the host is unreachable through the outbound",
    5: "the connection was refused", 6: "the outbound timed out", 7: "the command is not supported",
    8: "the address type is not supported",
}


def probe_target(url=None):
    if url is None:
        url = os.environ.get("MITA_OUTBOUND_PROBE_URL", "").strip() or DEFAULT_PROBE_URL
    parsed = urllib.parse.urlsplit(url)
    if parsed.scheme not in ("http", "https") or not parsed.hostname:
        raise ValueError("outbound probe URL must be an http(s) URL")
    port = parsed.port or (443 if parsed.scheme == "https" else 80)
    return parsed.scheme, parsed.hostname, port, (parsed.path or "/") + (f"?{parsed.query}" if parsed.query else "")


def _recv_exact(sock, size):
    data = b""
    while len(data) < size:
        chunk = sock.recv(size - len(data))
        if not chunk:
            raise ConnectionError("awgm-box closed the connection")
        data += chunk
    return data


def connect_outbound(entry, host, port, timeout):
    try:
        sock = socket.create_connection(("127.0.0.1", entry["port"]), timeout=timeout)
    except OSError as exc:
        raise ConnectionError("awgm-box is not listening for this outbound") from exc
    try:
        sock.settimeout(timeout)
        sock.sendall(b"\x05\x01\x02")  # SOCKS5, one method: username/password
        if _recv_exact(sock, 2) != b"\x05\x02":
            raise ConnectionError("awgm-box refused the local SOCKS5 login")
        user, password = b"mita", entry["password"].encode()
        sock.sendall(b"\x01" + bytes([len(user)]) + user + bytes([len(password)]) + password)
        if _recv_exact(sock, 2)[1] != 0:
            raise ConnectionError("awgm-box rejected the local SOCKS5 credentials")
        name = host.encode("idna")
        sock.sendall(b"\x05\x01\x00\x03" + bytes([len(name)]) + name + port.to_bytes(2, "big"))
        reply = _recv_exact(sock, 4)
        if reply[1] != 0:
            raise ConnectionError(SOCKS_REPLY_ERRORS.get(reply[1], f"SOCKS5 error {reply[1]}"))
        address_length = {1: 4, 4: 16}.get(reply[3])
        _recv_exact(sock, (address_length if address_length else _recv_exact(sock, 1)[0]) + 2)
        return sock
    except Exception:
        sock.close()
        raise


def probe_outbound(entry, timeout=PROBE_TIMEOUT, url=None):
    """Fetch the probe URL through one outbound. Returns {ok, latency_ms, error, checked_at}."""
    scheme, host, port, path = probe_target(url)
    started = time.monotonic()
    result = {"ok": False, "latency_ms": None, "error": "", "checked_at": storage.utc_now()}
    try:
        with connect_outbound(entry, host, port, timeout) as sock:
            stream = sock
            if scheme == "https":
                stream = ssl.create_default_context().wrap_socket(sock, server_hostname=host)
            stream.sendall(f"GET {path} HTTP/1.1\r\nHost: {host}\r\nUser-Agent: mita-outbound-check\r\n"
                           f"Connection: close\r\n\r\n".encode())
            status_line = b""
            while not status_line.endswith(b"\r\n") and len(status_line) < 1024:
                chunk = stream.recv(1)
                if not chunk:
                    break
                status_line += chunk
            parts = status_line.decode("latin-1").split()
            if len(parts) < 2 or not parts[1].isdigit():
                raise ConnectionError("the probe got no HTTP response")
            if not 200 <= int(parts[1]) < 400:
                raise ConnectionError(f"the probe URL answered HTTP {parts[1]}")
        result.update(ok=True, latency_ms=round((time.monotonic() - started) * 1000))
    except socket.timeout:
        result["error"] = f"no answer within {timeout} s"
    except ssl.SSLError as exc:
        result["error"] = f"TLS to the probe URL failed ({exc.reason or exc})"
    except (OSError, ConnectionError, ValueError) as exc:
        result["error"] = str(exc) or exc.__class__.__name__
    return result


def concise_probe_error(error):
    """Keep outbound diagnostics on one bounded line in logs and alerts."""
    return " ".join(str(error or "unknown error").split())[:300]


def probe_outbound_with_fallback(entry):
    """Only mark an outbound unavailable if two independent probe sites fail."""
    primary = probe_outbound(entry)
    if primary["ok"]:
        return primary
    fallback_url = os.environ.get("MITA_OUTBOUND_PROBE_FALLBACK_URL", "").strip() or FALLBACK_PROBE_URL
    primary_url = os.environ.get("MITA_OUTBOUND_PROBE_URL", "").strip() or DEFAULT_PROBE_URL
    if fallback_url == primary_url:
        return primary
    fallback = probe_outbound(entry, url=fallback_url)
    primary_error = concise_probe_error(primary["error"])
    if fallback["ok"]:
        print(f"[web] outbound {entry.get('name', '?')} primary probe failed ({primary_error}); "
              "fallback succeeded", flush=True)
        return fallback
    fallback["error"] = (f"primary: {primary_error}; "
                         f"fallback: {concise_probe_error(fallback['error'])}")
    return fallback


def check_outbound(name):
    with storage.LOCK:
        entry = next((e for e in outbounds.outbound_entries(storage.get_settings()) if e["name"] == name), None)
    if entry is None:
        return None
    result = probe_outbound_with_fallback(entry)
    OUTBOUND_HEALTH[name] = result
    return result


PREVIEW_PROBE_LOCK = threading.Lock()


def probe_unsaved_outbound(outbound):
    outbound_subscriptions.validate_subscription_outbound(outbound)
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        port = listener.getsockname()[1]
    entry = {"port": port, "password": secrets.token_urlsafe(24)}
    candidate = dict(outbound, tag="candidate")
    kind = "endpoints" if candidate["type"] in outbounds.OUTBOUND_ENDPOINT_TYPES else "outbounds"
    config = {"inbounds": [routing.loopback_socks("probe", port, entry["password"])],
              kind: [candidate], "route": {"final": "candidate"}}
    runner = routing.SingBoxBridge()
    try:
        runner.check(config)
        runner.start(config)
        return probe_outbound_with_fallback(entry)
    finally:
        runner.stop()


def check_all_outbounds():
    with storage.LOCK:
        names = [entry["name"] for entry in outbounds.outbound_entries(storage.get_settings())]
    for stale in set(OUTBOUND_HEALTH) - set(names):
        OUTBOUND_HEALTH.pop(stale, None)
    results = {}
    for name in names:
        result = check_outbound(name)
        if result is not None:
            results[name] = result
    return results


class OutboundHealthEventBus:
    def __init__(self):
        self.down = set()
        self.subscribers = []

    def subscribe(self, handler):
        self.subscribers.append(handler)

    def update(self, results):
        down = {name for name, result in results.items() if not result["ok"]}
        for name in sorted((down ^ self.down) & results.keys()):
            for handler in self.subscribers:
                handler(name, name in down, results[name])
        self.down = down


def outbound_alert_label(name):
    """Include the saved outbound, original subscription node name and endpoint."""
    entry = next((item for item in outbounds.outbound_entries(storage.get_settings()) if item["name"] == name), None)
    if entry is None:
        return name
    provider_name = (entry.get("subscription") or {}).get("server_name")
    label = f"{name} → {provider_name}" if provider_name and provider_name != name else name
    config = entry["outbound"]
    peer = (config.get("peers") or [None])[0] if config.get("type") == "awg" else None
    host = peer.get("address") if isinstance(peer, dict) else config.get("server")
    port = peer.get("port") if isinstance(peer, dict) else config.get("server_port") or config.get("server_ports")
    if isinstance(port, list):
        port = ",".join(str(value) for value in port)
    display_host = f"[{host}]" if isinstance(host, str) and ":" in host and not host.startswith("[") else host
    endpoint = f"{display_host}:{port}" if host and port else host
    return f"{label} ({endpoint})" if endpoint else label


def telegram_markdown_escape(value):
    """Escape untrusted outbound names and errors for Telegram MarkdownV2."""
    return re.sub(r"([_*\[\]()~`>#+\-=|{}.!\\])", lambda match: "\\" + match.group(1), str(value))


def telegram_outbound_alert(name, down, reason=""):
    title = "🔴 *Outbound недоступен*" if down else "🟢 *Outbound восстановлен*"
    lines = [title, "*Сервер:* " + telegram_markdown_escape(outbound_alert_label(name))]
    if down and reason:
        checks = re.fullmatch(r"primary:\s*(.*?);\s*fallback:\s*(.*)", reason, re.S)
        if checks:
            lines.append("*Google — основная проверка:* " + telegram_markdown_escape(checks.group(1)))
            lines.append("*Cloudflare — резервная проверка:* " + telegram_markdown_escape(checks.group(2)))
        else:
            lines.append("*Причина:* " + telegram_markdown_escape(reason))
    return "\n".join(lines)


class OutboundAlertChannel:
    def __init__(self, send):
        self.send = send
        self.settings = None
        self.down = set()
        self.pending = deque(maxlen=256)

    def configure(self, settings, results):
        active = settings if settings["enabled"] else None
        if active != self.settings:
            self.settings = active
            self.pending.clear()
            self.down.clear()
            for name, result in sorted(results.items()):
                if not result["ok"]:
                    self.on_health(name, True, result)
        self.down.intersection_update(results)

    def on_health(self, name, down, result=None):
        if self.settings is None or down == (name in self.down):
            return
        if down:
            self.down.add(name)
        else:
            self.down.remove(name)
        reason = concise_probe_error(result["error"]) if down and result and result.get("error") else ""
        self.pending.append((name, down, reason, None))

    def deliver(self):
        while self.pending:
            name, down, reason, remaining = self.pending[0]
            status = "is down" if down else "has recovered"
            message = f"Mita: outbound {outbound_alert_label(name)} {status}."
            if down and reason:
                message += f" Reason: {reason.rstrip('.')}."
            if "chat_ids" in self.settings and self.settings["chat_ids"]:
                message = telegram_outbound_alert(name, down, reason)
                # Keep individual delivery progress so one blocked chat does not cause
                # successful recipients to get duplicate alerts on the next check.
                failed = []
                for chat_id in remaining if remaining is not None else self.settings["chat_ids"]:
                    try:
                        self.send({**self.settings, "chat_ids": [chat_id],
                                   "_parse_mode": "MarkdownV2"}, message)
                    except (OSError, ValueError):
                        failed.append(chat_id)
                if failed:
                    self.pending[0] = (name, down, reason, failed)
                    raise OSError("Telegram alert delivery failed for one or more recipients")
            else:
                self.send(self.settings, message)
            self.pending.popleft()


def confirm_outbound_failures(results, previously_down, stop_event):
    """Ignore a transient failure unless two follow-up checks also fail."""
    pending = {name for name, result in results.items()
               if not result["ok"] and name not in previously_down}
    for name in sorted(pending):
        print(f"[web] outbound {name} probe failed; confirming: "
              f"{concise_probe_error(results[name]['error'])}", flush=True)
    for _ in range(HEALTH_CONFIRM_RETRIES):
        if not pending:
            break
        if stop_event.wait(HEALTH_CONFIRM_DELAY):
            return None
        for name in sorted(pending):
            latest = check_outbound(name)
            if latest is None:
                results.pop(name, None)
                pending.remove(name)
            else:
                results[name] = latest
                if latest["ok"]:
                    pending.remove(name)
    return results


def outbound_health_worker(stop_event):
    delay = 15  # first check shortly after sing-box starts
    bus = OutboundHealthEventBus()
    channels = [
        ("Telegram", notify.telegram_settings, OutboundAlertChannel(notify.send_telegram_message)),
        ("SMTP", notify.smtp_settings, OutboundAlertChannel(notify.send_smtp_message)),
    ]
    for _, _, channel in channels:
        bus.subscribe(channel.on_health)
    while not stop_event.wait(delay):
        delay = HEALTH_INTERVAL
        try:
            results = check_all_outbounds()
            results = confirm_outbound_failures(results, bus.down, stop_event)
            if results is None:
                return
        except (storage.StateError, ValueError, OSError) as exc:
            print(f"[web] outbound health check failed: {exc}", flush=True)
            continue
        for name, result in results.items():
            if not result["ok"]:
                print(f"[web] outbound {name} health check failed: "
                      f"{concise_probe_error(result['error'])}", flush=True)
        ready = []
        for name, load, channel in channels:
            try:
                channel.configure(load(), results)
            except (storage.StateError, ValueError, OSError):
                print(f"[web] Could not load {name} notification settings", flush=True)
                continue
            ready.append((name, channel))
        bus.update(results)
        delay = HEALTH_DOWN_INTERVAL if bus.down else HEALTH_INTERVAL
        for name, channel in ready:
            if stop_event.is_set():
                return
            try:
                channel.deliver()
            except (storage.StateError, ValueError, OSError):
                print(f"[web] {name} outbound notification failed; retrying on the next health check", flush=True)
