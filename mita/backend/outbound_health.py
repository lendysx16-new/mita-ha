import os
import re
import secrets
import socket
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from collections import deque

from . import helper, notify, outbound_subscriptions, outbounds, routing, storage


DEFAULT_PROBE_URL = "https://www.gstatic.com/generate_204"
FALLBACK_PROBE_URL = "https://cp.cloudflare.com/generate_204"
PROBE_TIMEOUT = 8
HEALTH_INTERVAL = 5 * 60
HEALTH_DOWN_INTERVAL = 30
HEALTH_CONFIRM_RETRIES = 2
HEALTH_CONFIRM_DELAY = 5
OUTBOUND_HEALTH = {}


def probe_target(url=None):
    if url is None:
        url = os.environ.get("MITA_OUTBOUND_PROBE_URL", "").strip() or DEFAULT_PROBE_URL
    parsed = urllib.parse.urlsplit(url)
    if parsed.scheme not in ("http", "https") or not parsed.hostname:
        raise ValueError("outbound probe URL must be an http(s) URL")
    port = parsed.port or (443 if parsed.scheme == "https" else 80)
    return parsed.scheme, parsed.hostname, port, (parsed.path or "/") + (f"?{parsed.query}" if parsed.query else "")


def probe_outbound(entry, timeout=PROBE_TIMEOUT, url=None):
    if url is None:
        url = os.environ.get("MITA_OUTBOUND_PROBE_URL", "").strip() or DEFAULT_PROBE_URL
    probe_target(url)
    return helper.run("outbound-probe", {"entry": {
        "port": entry["port"], "password": entry["password"],
    }, "timeout": timeout, "url": url})


def concise_probe_error(error):
    return " ".join(str(error or "unknown error").split())[:300]


def probe_outbound_with_fallback(entry):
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
        state = helper.run("outbound-health-transition", {"previous": sorted(self.down), "results": results})
        for event in state["events"]:
            for handler in self.subscribers:
                handler(event["name"], event["down"], results[event["name"]])
        self.down = set(state["down"])


def outbound_alert_label(name):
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

    def apply_state(self, action, **values):
        state = helper.run("outbound-alert-state", {
            "action": action, "active": self.settings is not None,
            "state": {"down": sorted(self.down), "pending": [
                {"name": name, "down": down, "reason": reason, "remaining": remaining}
                for name, down, reason, remaining in self.pending
            ]}, **values,
        })
        self.down = set(state.get("down") or [])
        self.pending = deque(((item["name"], item["down"], item["reason"], item.get("remaining"))
                              for item in state.get("pending") or []), maxlen=256)

    def configure(self, settings, results):
        active = settings if settings["enabled"] else None
        changed = active != self.settings
        self.settings = active
        self.apply_state("configure", changed=changed, results=results)

    def on_health(self, name, down, result=None):
        self.apply_state("event", name=name, down=down, reason=(result or {}).get("error") or "")

    def deliver(self):
        while self.pending:
            name, down, reason, remaining = self.pending[0]
            status = "is down" if down else "has recovered"
            message = f"Mita: outbound {outbound_alert_label(name)} {status}."
            if down and reason:
                message += f" Reason: {reason.rstrip('.')}."
            if "chat_ids" in self.settings and self.settings["chat_ids"]:
                message = telegram_outbound_alert(name, down, reason)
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
    delay = 15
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


class NativeHealthPublisher:
    def __init__(self):
        self.bus = OutboundHealthEventBus()
        self.channels = [
            ("Telegram", notify.telegram_settings, OutboundAlertChannel(notify.send_telegram_message)),
            ("SMTP", notify.smtp_settings, OutboundAlertChannel(notify.send_smtp_message)),
        ]
        for _, _, channel in self.channels:
            self.bus.subscribe(channel.on_health)

    def publish(self, samples, stop_event):
        with storage.LOCK:
            if stop_event.is_set():
                return sorted(self.bus.down)
            current = {entry["name"]: entry for entry in outbounds.outbound_entries(storage.get_settings())}
            for stale in set(OUTBOUND_HEALTH) - set(current):
                OUTBOUND_HEALTH.pop(stale, None)
            results = {}
            for name, sample in samples.items():
                if name in current and current[name] == sample["entry"]:
                    result = sample["result"]
                    OUTBOUND_HEALTH[name] = result
                    results[name] = result
        for name, result in results.items():
            if not result["ok"]:
                print(f"[web] outbound {name} health check failed: "
                      f"{concise_probe_error(result['error'])}", flush=True)
        ready = []
        for name, load, channel in self.channels:
            try:
                channel.configure(load(), results)
            except (storage.StateError, ValueError, OSError):
                print(f"[web] Could not load {name} notification settings", flush=True)
                continue
            ready.append((name, channel))
        self.bus.update(results)
        for name, channel in ready:
            if stop_event.is_set():
                break
            try:
                channel.deliver()
            except (storage.StateError, ValueError, OSError):
                print(f"[web] {name} outbound notification failed; retrying on the next health check", flush=True)
        return sorted(self.bus.down)
