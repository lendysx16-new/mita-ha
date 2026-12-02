import base64
import json
import os
import time
import urllib.error
import urllib.request
from pathlib import Path

from . import helper, storage


HY2_CONFIG_PATH = Path("/hysteria-config/hysteria2.yaml")
HY2_TRAFFIC_PATH = storage.DATA_DIR / "hysteria2-traffic.json"
HY2_GENERATION_PATH = Path("/run/hysteria2/generation")


HY2_AUTH_PORT = 8097
HY2_STATS_PORT = 9090


def hy2_traffic_state():
    state = storage.load_json(HY2_TRAFFIC_PATH, {})
    if state.get("version") == 3:
        return state
    if state.get("version") != 2:
        state = {"hours": state, "counters": {}}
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
    return helper.run("hy2-traffic-rows", {"state": hy2_traffic_state(), "now": int(time.time())})


def hy2_credential(username, password):
    raw = json.dumps([username, password], separators=(",", ":"), ensure_ascii=False).encode()
    return base64.urlsafe_b64encode(raw).decode().rstrip("=")


def hy2_authenticate(auth):
    if not isinstance(auth, str):
        return None
    with storage.LOCK:
        return helper.run("hy2-authenticate", {"auth": auth, "users": storage.get_users()}) or None


def hy2_accounts(users):
    result = {}
    for user in users:
        records = [(user["username"], user["password"])] if user.get("legacy_enabled", True) else []
        records += [(device["mita_username"], device["password"]) for device in user.get("devices", [])]
        for name, password in records:
            result[name] = (password, bool(user.get("allow_private_ip")))
    return result


def hysteria2_config(settings, users):
    return helper.run("hy2-config", {
        "settings": settings, "users": users,
        "cert": os.environ.get("MITA_HY2_TLS_CERT") or "",
        "key": os.environ.get("MITA_HY2_TLS_KEY") or "",
    })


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
    global HY2_LAST_ACCOUNTS
    with storage.LOCK:
        settings = storage.get_settings()
        accounts = hy2_accounts(storage.get_users())
        if settings.get("hysteria2_enabled"):
            config = hysteria2_config(settings, storage.get_users())
            encoded = json.dumps(config, indent=2, ensure_ascii=False) + "\n"
            exists = HY2_CONFIG_PATH.exists()
            if not exists or HY2_CONFIG_PATH.read_text() != encoded:
                if exists:
                    try:
                        poll_hysteria2_traffic()
                    except (ValueError, OSError, storage.StateError, urllib.error.URLError):
                        pass
                storage.write_json(HY2_CONFIG_PATH, config)
        else:
            HY2_CONFIG_PATH.unlink(missing_ok=True)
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
    with storage.LOCK:
        if not storage.get_settings().get("hysteria2_enabled"):
            return
        generation = hy2_generation()
        traffic = hy2_api("/traffic")
        if not isinstance(traffic, dict):
            raise ValueError("Hysteria returned invalid traffic statistics")
        if generation != hy2_generation():
            raise ValueError("Hysteria restarted during traffic collection")
        state = helper.run("hy2-traffic-checkpoint", {
            "state": hy2_traffic_state(), "traffic": traffic,
            "generation": generation, "now": int(time.time()),
        })
        storage.write_json(HY2_TRAFFIC_PATH, state)


def hysteria2_traffic_worker(stop_event):
    while not stop_event.wait(60):
        try:
            poll_hysteria2_traffic()
        except (ValueError, OSError, storage.StateError, urllib.error.URLError) as exc:
            print(f"[web] Hysteria 2 traffic collection failed: {type(exc).__name__}", flush=True)
