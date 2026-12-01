"""The optional Hysteria 2 server: config, auth, status and traffic accounting."""
import base64
import json
import os
import re
import secrets
import time
import urllib.error
import urllib.parse
import urllib.request
from datetime import datetime, timezone
from pathlib import Path

from . import routing, storage, traffic_stats


HY2_CONFIG_PATH = Path("/hysteria-config/hysteria2.yaml")
HY2_TRAFFIC_PATH = storage.DATA_DIR / "hysteria2-traffic.json"
HY2_GENERATION_PATH = Path("/run/hysteria2/generation")


HY2_AUTH_PORT = 8097
HY2_STATS_PORT = 9090


def hy2_traffic_state():
    """Load historical hourly totals and the last durable Hysteria counters.

    Old installations stored the hourly buckets directly at the top level.
    """
    state = storage.load_json(HY2_TRAFFIC_PATH, {})
    if state.get("version") == 3:
        return state
    if state.get("version") != 2:
        state = {"hours": state, "counters": {}}
    # Older versions wrote [tx, rx] into [download, upload] buckets.
    # Keep the cumulative baselines in API order so the next poll counts only new bytes.
    state["hours"] = {
        name: {hour: [counts[1], counts[0]] for hour, counts in buckets.items()
               if isinstance(counts, list) and len(counts) == 2}
        for name, buckets in state["hours"].items() if isinstance(buckets, dict)
    }
    state["version"] = 3
    return state


def hy2_generation():
    return HY2_GENERATION_PATH.read_text().strip() if HY2_GENERATION_PATH.exists() else ""


def hy2_hourly_buckets(buckets, now):
    if not isinstance(buckets, dict):
        return
    for key, counts in buckets.items():
        try:
            hour = int(key)
            if not isinstance(counts, list) or len(counts) != 2:
                continue
            down, up = int(counts[0]), int(counts[1])
            if min(down, up, hour) >= 0 and hour <= now:
                yield hour, down, up
        except (ValueError, TypeError, OverflowError):
            continue


def hy2_traffic_rows():
    state = hy2_traffic_state()
    history = state["hours"]
    last_samples = state.get("last_activity", {})
    now_seconds = int(time.time())
    now = now_seconds // 3600
    result = {}
    for account_id, buckets in history.items():
        if not isinstance(buckets, dict):
            continue
        sums = [[0, 0] for _ in range(3)]
        last_hour = None
        for hour, down, up in hy2_hourly_buckets(buckets, now):
            age = now - hour
            for i, window in enumerate((24, 7 * 24, 30 * 24)):
                if age < window:
                    sums[i][0] += down
                    sums[i][1] += up
            if age < 30 * 24 and (down or up):
                last_hour = hour if last_hour is None else max(last_hour, hour)
        last = "-"
        if last_hour is not None:
            seconds = last_samples.get(account_id)
            if type(seconds) is not int or not last_hour * 3600 <= seconds <= now_seconds:
                seconds = last_hour * 3600
            last = datetime.fromtimestamp(seconds, tz=timezone.utc).isoformat().replace("+00:00", "Z")
        result[account_id] = {
            **{field: traffic_stats.format_iec_bytes(value) for field, value in zip(traffic_stats.TRAFFIC_FIELDS, sum(sums, []))},
            "last_active": last,
        }
    return result


def hy2_credential(username, password):
    """Hysteria takes one password string; encode the existing credential pair losslessly."""
    raw = json.dumps([username, password], separators=(",", ":"), ensure_ascii=False).encode()
    return base64.urlsafe_b64encode(raw).decode().rstrip("=")


def hy2_authenticate(auth):
    if not isinstance(auth, str) or len(auth) > 4096 or not re.fullmatch(r"[A-Za-z0-9_-]+", auth):
        return None
    try:
        raw = base64.b64decode(auth + "=" * (-len(auth) % 4), altchars=b"-_", validate=True)
        credentials = json.loads(raw)
    except (ValueError, UnicodeDecodeError):
        return None
    if not (isinstance(credentials, list) and len(credentials) == 2
            and all(isinstance(value, str) for value in credentials)):
        return None
    username, password = credentials
    # compare_digest(str, str) throws for non-ASCII input. Reject invalid UTF-8
    # (including JSON lone surrogates) before entering the account loop.
    try:
        username_bytes, password_bytes = username.encode("utf-8"), password.encode("utf-8")
    except UnicodeError:
        return None
    with storage.LOCK:
        for user in storage.get_users():
            if user.get("legacy_enabled", True) and secrets.compare_digest(username_bytes, user["username"].encode("utf-8")):
                return username if secrets.compare_digest(password_bytes, user["password"].encode("utf-8")) else None
            for device in user.get("devices", []):
                if secrets.compare_digest(username_bytes, device.get("mita_username", "").encode("utf-8")):
                    return username if secrets.compare_digest(password_bytes, device["password"].encode("utf-8")) else None
    return None


def hy2_accounts(users):
    """Active credential IDs, secrets, outbound overrides and LAN permission."""
    result = {}
    for user in users:
        records = [(user["username"], user["password"])] if user.get("legacy_enabled", True) else []
        records += [(device["mita_username"], device["password"]) for device in user.get("devices", [])]
        for name, password in records:
            result[name] = (password, bool(user.get("allow_private_ip")))
    return result


HY2_LOOPBACK = ('cidr("127.0.0.0/8")', 'cidr("::1/128")',
                'cidr("0.0.0.0/8")', 'cidr("::/128")',
                'cidr("::ffff:127.0.0.0/104")')
HY2_PRIVATE = ('cidr("10.0.0.0/8")', 'cidr("172.16.0.0/12")',
               'cidr("192.168.0.0/16")', 'cidr("169.254.0.0/16")',
               'cidr("100.64.0.0/10")', 'cidr("fc00::/7")', 'cidr("fe80::/10")')


def hysteria2_config(settings, users):
    """Hysteria 2.14+ ACL mirrors Mita's router and private-IP permissions."""
    port = int(settings.get("hysteria2_port", 443))
    if not 1 <= port <= 65535:
        raise ValueError("invalid Hysteria 2 UDP port")
    accounts = hy2_accounts(users)
    rules = [{"outbound": "reject", "match": " || ".join(HY2_LOOPBACK)}]
    allowed_lan = sorted(name for name, (_, allowed) in accounts.items() if allowed)
    private_match = "(" + " || ".join(HY2_PRIVATE) + ")"
    if allowed_lan:
        private_match += " && !(auth.id in " + json.dumps(allowed_lan) + ")"
    rules.append({"outbound": "reject", "match": private_match})

    if routing.routing_enabled(settings):
        outbounds = [{"name": "router", "type": "socks5", "socks5": {
            "addr": f"127.0.0.1:{routing.ROUTER_PORT}", "username": "mita",
            "password": routing.router_password(settings),
        }}]
        rules.append({"outbound": "router"})
    else:
        outbounds = [{"name": "direct", "type": "direct"}]
        rules.append({"outbound": "direct"})
    return {
        "listen": f":{port}",
        "tls": {"cert": os.environ.get("MITA_HY2_TLS_CERT") or "/certs/fullchain.pem",
                "key": os.environ.get("MITA_HY2_TLS_KEY") or "/certs/privkey.pem"},
        "auth": {"type": "http", "http": {"url":
            f"http://127.0.0.1:{HY2_AUTH_PORT}/auth/{settings['hysteria2_auth_secret']}"}},
        "trafficStats": {"listen": f"127.0.0.1:{HY2_STATS_PORT}",
                         "secret": settings["hysteria2_stats_secret"]},
        "outbounds": outbounds,
        "acl": {"rules": rules},
    }


HY2_LAST_ACCOUNTS = None
HY2_PENDING_KICKS = set()


def hy2_api(path, method="GET", payload=None, timeout=3):
    settings = storage.get_settings()
    secret = settings.get("hysteria2_stats_secret", "")
    if not settings.get("hysteria2_enabled") or not secret:
        return {}
    request = urllib.request.Request(
        f"http://127.0.0.1:{HY2_STATS_PORT}{path}",
        data=json.dumps(payload).encode() if payload is not None else None,
        headers={"Authorization": secret, "Content-Type": "application/json"},
        method=method,
    )
    with urllib.request.urlopen(request, timeout=timeout) as response:
        data = response.read(1024 * 1024 + 1)
    if len(data) > 1024 * 1024:
        raise ValueError("Hysteria traffic response too large")
    return json.loads(data) if data else {}


HY2_STATUS_TTL = 10
HY2_STATUS_CACHE = {"at": 0.0, "value": None}


def hysteria2_status():
    """Whether the optional Hysteria server answers, for the admin panel (cached briefly)."""
    if not storage.get_settings().get("hysteria2_enabled"):
        return {"enabled": False}
    now = time.monotonic()
    if HY2_STATUS_CACHE["value"] is not None and now - HY2_STATUS_CACHE["at"] < HY2_STATUS_TTL:
        return HY2_STATUS_CACHE["value"]
    status = {"enabled": True, "running": False, "online": 0, "error": ""}
    if not HY2_CONFIG_PATH.exists():
        status["error"] = ("the Hysteria config was not written: the backend needs the hysteria-config volume "
                           "from compose.yaml")
    else:
        try:
            online = hy2_api("/online", timeout=1.5)
            status["running"] = True
            status["online"] = sum(value for value in online.values() if type(value) is int) if isinstance(
                online, dict) else 0
        except (OSError, ValueError, urllib.error.URLError):
            status["error"] = ("Hysteria is not answering. Start it with `docker compose --profile hysteria2 up -d` "
                               "and check `docker compose logs hysteria2` (certificate paths, UDP port in use)")
    HY2_STATUS_CACHE.update(at=now, value=status)
    return status


def sync_hysteria2_config():
    """Only rewrite the config on changes; restarting Hysteria drops its QUIC sessions."""
    global HY2_LAST_ACCOUNTS
    with storage.LOCK:
        settings = storage.get_settings()
        accounts = hy2_accounts(storage.get_users())
        if settings.get("hysteria2_enabled"):
            config = hysteria2_config(settings, storage.get_users())
            encoded = json.dumps(config, indent=2, ensure_ascii=False) + "\n"  # JSON is valid YAML.
            exists = HY2_CONFIG_PATH.exists()
            if not exists or HY2_CONFIG_PATH.read_text() != encoded:
                # The watcher restarts Hysteria on config changes. Save the
                # counters before the old process disappears, if it is running.
                if exists:
                    try:
                        poll_hysteria2_traffic()
                    except (ValueError, OSError, storage.StateError, urllib.error.URLError):
                        pass  # The optional Hysteria container may be stopped.
                storage.write_json(HY2_CONFIG_PATH, config)
        else:
            HY2_CONFIG_PATH.unlink(missing_ok=True)
        # Rotation or deletion must also disconnect already-authenticated sessions.
        stale = (sorted(name for name, record in HY2_LAST_ACCOUNTS.items()
                        if accounts.get(name, (None,))[0] != record[0])
                 if HY2_LAST_ACCOUNTS is not None else [])
        HY2_PENDING_KICKS.update(stale)
        HY2_LAST_ACCOUNTS = accounts
    if HY2_PENDING_KICKS and settings.get("hysteria2_enabled"):
        hy2_api("/kick", method="POST", payload=sorted(HY2_PENDING_KICKS))
        HY2_PENDING_KICKS.clear()


def hysteria2_config_worker(stop_event):
    while not stop_event.wait(2):
        try:
            sync_hysteria2_config()
        except (ValueError, OSError, storage.StateError, urllib.error.URLError) as exc:
            print(f"[web] Hysteria 2 sync failed: {type(exc).__name__}", flush=True)


def poll_hysteria2_traffic():
    """Checkpoint cumulative counters without resetting server-side statistics.

    Persisting the last sample together with hourly deltas avoids losing bytes
    when a disk write or the backend fails after fetching a sample.
    """
    with storage.LOCK:
        if not storage.get_settings().get("hysteria2_enabled"):
            return
        generation = hy2_generation()
        traffic = hy2_api("/traffic")
        if not isinstance(traffic, dict):
            raise ValueError("Hysteria returned invalid traffic statistics")
        if generation != hy2_generation():
            raise ValueError("Hysteria restarted during traffic collection")
        state = hy2_traffic_state()
        history = state["hours"]
        previous = state["counters"] if state.get("generation", "") == generation else {}
        sampled_at = int(time.time())
        current_hour = sampled_at // 3600
        last_activity = state.get("last_activity", {})
        for name, counters in traffic.items():
            if not isinstance(name, str) or not isinstance(counters, dict):
                continue
            tx, rx = counters.get("tx"), counters.get("rx")
            if not all(type(value) is int and 0 <= value <= 10**15 for value in (tx, rx)):
                continue
            last = previous.get(name)
            if (isinstance(last, list) and len(last) == 2
                    and all(type(value) is int and value >= 0 for value in last)
                    and tx >= last[0] and rx >= last[1]):
                delta_tx, delta_rx = tx - last[0], rx - last[1]
            else:
                # Hysteria restarted: its in-memory cumulative counters reset.
                delta_tx, delta_rx = tx, rx
            if delta_tx or delta_rx:
                buckets = history.setdefault(name, {})
                entry = buckets.setdefault(str(current_hour), [0, 0])
                entry[0] += delta_rx  # Remote to server to client (download)
                entry[1] += delta_tx  # Client to server to remote (upload)
                last_activity[name] = sampled_at
            previous[name] = [tx, rx]
        floor = current_hour - 30 * 24
        state["hours"] = {name: {key: value for key, value in buckets.items() if int(key) >= floor}
                          for name, buckets in history.items()}
        state["counters"] = previous
        state["last_activity"] = {name: stamp for name, stamp in last_activity.items()
                                  if name in state["hours"] and type(stamp) is int
                                  and floor * 3600 <= stamp <= sampled_at}
        state["generation"] = generation
        storage.write_json(HY2_TRAFFIC_PATH, state)


def hysteria2_traffic_worker(stop_event):
    while not stop_event.wait(60):
        try:
            poll_hysteria2_traffic()
        except (ValueError, OSError, storage.StateError, urllib.error.URLError) as exc:
            print(f"[web] Hysteria 2 traffic collection failed: {type(exc).__name__}", flush=True)
