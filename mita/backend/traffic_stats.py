"""Per-user traffic: Mieru counters, history buckets and the Traffic view."""
import json
import os
import re
import subprocess
from datetime import datetime, timezone

from . import hysteria, storage, subscription_feed


def parse_mita_users_output(output):
    lines = []
    for raw in output.splitlines():
        line = raw.strip()
        if line.startswith("INFO "):
            line = line[5:].lstrip()
        if line:
            lines.append(line)

    header_index = next(
        (i for i, line in enumerate(lines) if line.startswith("User") and "LastActive" in line),
        None,
    )
    if header_index is None:
        return []

    header = re.split(r"\s{2,}", lines[header_index])
    aliases = {
        "User": "username",
        "LastActive": "last_active",
        "1DayDown": "day_down",
        "1DayDownload": "day_down",
        "1DayUp": "day_up",
        "1DayUpload": "day_up",
        "7DaysDown": "week_down",
        "7DaysDownload": "week_down",
        "7DaysUp": "week_up",
        "7DaysUpload": "week_up",
        "30DaysDown": "month_down",
        "30DaysDownload": "month_down",
        "30DaysUp": "month_up",
        "30DaysUpload": "month_up",
    }

    result = []
    for line in lines[header_index + 1:]:
        fields = re.split(r"\s{2,}", line)
        if len(fields) != len(header):
            continue
        row = {
            "username": "",
            "last_active": "-",
            "day_down": "-",
            "day_up": "-",
            "week_down": "-",
            "week_up": "-",
            "month_down": "-",
            "month_up": "-",
        }
        for key, value in zip(header, fields):
            target = aliases.get(key)
            if target:
                row[target] = value
        if row["username"]:
            result.append(row)
    return result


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
    value = str(value or "").strip()
    if not value or value == "-":
        return 0
    match = re.fullmatch(r"([0-9]+(?:\.[0-9]+)?)(B|KiB|MiB|GiB|TiB|PiB)", value)
    if not match:
        return 0
    scale = {
        "B": 1,
        "KiB": 1024,
        "MiB": 1024 ** 2,
        "GiB": 1024 ** 3,
        "TiB": 1024 ** 4,
        "PiB": 1024 ** 5,
    }[match.group(2)]
    return int(float(match.group(1)) * scale)


def format_iec_bytes(value):
    value = int(value)
    if value < 1024:
        return f"{value}B"
    units = ["KiB", "MiB", "GiB", "TiB", "PiB"]
    size = float(value)
    for unit in units:
        size /= 1024.0
        if size < 1024.0 or unit == units[-1]:
            return f"{size:.1f}{unit}"
    return f"{value}B"


def latest_activity(values):
    best_text = "-"
    best_dt = None
    for value in values:
        value = str(value or "").strip()
        if not value or value == "-":
            continue
        try:
            parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
        except ValueError:
            continue
        if best_dt is None or parsed > best_dt:
            best_dt = parsed
            best_text = value
    return best_text


def summarize_traffic_rows(rows):
    fields = ("day_down", "day_up", "week_down", "week_up", "month_down", "month_up")
    result = {key: format_iec_bytes(sum(parse_iec_bytes(row.get(key)) for row in rows)) for key in fields}
    result["last_active"] = latest_activity(row.get("last_active") for row in rows)
    return result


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
    """Traffic buckets of the given Mieru/Hysteria accounts for the last TRAFFIC_HISTORY_DAYS days.

    Returns [{"start": unix_ms, "width": ms, "down": bytes, "up": bytes}] sorted by start. Buckets are
    hourly where the data allows it (Hysteria always, Mieru for 8 days), so the browser can group
    them into calendar days in its own time zone.
    """
    now = now if now is not None else datetime.now(timezone.utc)
    now_ms = int(now.timestamp() * 1000)
    since = now_ms - TRAFFIC_HISTORY_DAYS * 24 * HOUR_MS
    totals = {}

    def add(start, width, down, up):
        if width <= 0 or start + width <= since or start > now_ms or (down <= 0 and up <= 0):
            return
        total = totals.setdefault((start, width), [0, 0])
        total[0] += max(down, 0)
        total[1] += max(up, 0)

    hy2_hours = hysteria.hy2_traffic_state()["hours"]
    for account in accounts:
        for start, width, down, up in get_mita_traffic_history(account):
            add(start, width, down, up)
        for hour, down, up in hysteria.hy2_hourly_buckets(hy2_hours.get(account), now_ms // HOUR_MS):
            add(hour * HOUR_MS, HOUR_MS, down, up)
    return [{"start": start, "width": width, "down": down, "up": up}
            for (start, width), (down, up) in sorted(totals.items())]


def user_traffic_accounts(user):
    """The legacy account and every device account of a user."""
    return [user["username"]] + [d["mita_username"] for d in user.get("devices", []) if d.get("mita_username")]


def merge_protocol_traffic(mita_row, hy2_row):
    if not hy2_row:
        return mita_row
    merged = dict(mita_row)
    for field in TRAFFIC_FIELDS:
        merged[field] = format_iec_bytes(parse_iec_bytes(mita_row.get(field)) + parse_iec_bytes(hy2_row[field]))
    merged["last_active"] = latest_activity((mita_row.get("last_active"), hy2_row["last_active"]))
    return merged


def get_traffic_view():
    raw_rows = get_mita_user_traffic()
    raw_by_username = {row["username"]: row for row in raw_rows}
    hy2_rows = hysteria.hy2_traffic_rows()
    result = []

    for user in storage.get_users():
        children = []
        legacy_row = raw_by_username.get(user["username"])
        if not legacy_row and user["username"] in hy2_rows:
            legacy_row = {"username": user["username"]}
        if legacy_row:
            children.append({"name": "Legacy", "kind": "legacy", **merge_protocol_traffic(
                legacy_row, hy2_rows.get(user["username"]))})

        for device in user.get("devices", []):
            row = raw_by_username.get(device.get("mita_username"))
            if row:
                children.append({
                    "name": subscription_feed.device_display_name(device),
                    "kind": "device",
                    "device_id": device.get("id", ""),
                    **merge_protocol_traffic(row, hy2_rows.get(device.get("mita_username"))),
                })
            else:
                empty = {
                    "name": subscription_feed.device_display_name(device),
                    "kind": "device",
                    "device_id": device.get("id", ""),
                    "username": device.get("mita_username", ""),
                    "last_active": "-",
                    "day_down": "0B",
                    "day_up": "0B",
                    "week_down": "0B",
                    "week_up": "0B",
                    "month_down": "0B",
                    "month_up": "0B",
                }
                children.append(merge_protocol_traffic(empty, hy2_rows.get(device.get("mita_username"))))

        totals = summarize_traffic_rows(children)
        result.append({
            "username": user["username"],
            **totals,
            "children": children,
        })

    return result
