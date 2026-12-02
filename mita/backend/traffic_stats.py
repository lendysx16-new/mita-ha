"""Per-user traffic: Mieru counters, history buckets and the Traffic view."""
import json
import os
import subprocess
from datetime import datetime, timezone

from . import helper, hysteria, storage, subscription_feed


def parse_mita_users_output(output):
    return helper.run("traffic-parse-users", {"output": output})


def get_mita_user_traffic():
    proc = subprocess.run(
        ["/usr/bin/mita", "get", "users"],
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
        timeout=10,
        env=os.environ.copy(),
    )
    output = proc.stdout.strip()
    if proc.returncode != 0:
        raise RuntimeError(output or "mita get users failed")
    return parse_mita_users_output(output)


def parse_iec_bytes(value):
    return helper.run("traffic-parse-bytes", {"value": str(value or "")})


def format_iec_bytes(value):
    return helper.run("traffic-format-bytes", {"bytes": int(value)})


def latest_activity(values):
    return helper.run("traffic-latest", {"values": [str(value or "") for value in values]})


def summarize_traffic_rows(rows):
    return helper.run("traffic-summarize", {"rows": list(rows)})


TRAFFIC_FIELDS = ("day_down", "day_up", "week_down", "week_up", "month_down", "month_up")


TRAFFIC_HISTORY_DAYS = 32  # 30 calendar days plus room for any browser time zone
HOUR_MS = 3600 * 1000


def get_mita_traffic_history(account):
    """Mieru buckets for one account: [[start_ms, width_ms, down, up], ...] (hourly, then UTC days)."""
    proc = subprocess.run(
        ["/usr/bin/mita", "get", "users", "history", account],
        stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=10,
    )
    if proc.returncode != 0:
        raise RuntimeError("Mieru traffic history is unavailable")
    try:
        rows = json.loads(proc.stdout)
        if not isinstance(rows, list):
            raise ValueError
        return [tuple(int(value) for value in row) for row in rows if isinstance(row, list) and len(row) == 4]
    except (ValueError, TypeError) as exc:
        raise RuntimeError("Mieru returned invalid traffic history") from exc


def get_traffic_history(accounts, now=None):
    """Merge protocol buckets without changing the existing on-disk history."""
    now = now if now is not None else datetime.now(timezone.utc)
    now_ms = int(now.timestamp() * 1000)
    hy2_hours = hysteria.hy2_traffic_state()["hours"]
    rows = []
    for account in accounts:
        rows.extend(get_mita_traffic_history(account))
        rows.extend((hour * HOUR_MS, HOUR_MS, down, up)
                    for hour, down, up in hysteria.hy2_hourly_buckets(hy2_hours.get(account), now_ms // HOUR_MS))
    return helper.run("traffic-history", {"rows": rows, "now": now_ms})


def user_traffic_accounts(user):
    """The legacy account and every device account of a user."""
    return [user["username"]] + [d["mita_username"] for d in user.get("devices", []) if d.get("mita_username")]


def merge_protocol_traffic(mita_row, hy2_row):
    if not hy2_row:
        return mita_row
    return helper.run("traffic-merge", {"mieru": mita_row, "hy2": hy2_row})


def get_traffic_view():
    raw_rows = get_mita_user_traffic()
    hy2_rows = hysteria.hy2_traffic_rows()
    # The helper only needs display metadata, not passwords or subscription tokens.
    users = [{
        "username": user["username"],
        "devices": [{"id": d.get("id", ""), "account": d.get("mita_username", ""),
                     "name": subscription_feed.device_display_name(d)}
                    for d in user.get("devices", [])],
    } for user in storage.get_users()]
    return helper.run("traffic-view", {"users": users, "mieru": raw_rows, "hy2": hy2_rows})
