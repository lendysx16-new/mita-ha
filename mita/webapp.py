#!/usr/bin/env python3
import argparse
import base64
import ipaddress
import contextlib
import copy
import html
import hashlib
import hmac
import fcntl
import io
import mmap
import json
import os
import re
import secrets
import signal
import shutil
import smtplib
import socket
import ssl
import subprocess
import tarfile
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from collections import deque
from datetime import datetime, timedelta, timezone
from email.errors import MessageError
from email.headerregistry import Address
from email.message import EmailMessage

try:
    import psycopg2
except ImportError:
    psycopg2 = None
try:
    import yaml
except ImportError:
    yaml = None

from http import HTTPStatus
from http.client import HTTPException, HTTPSConnection
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

DATA_DIR = Path("/data")
USERS_PATH = DATA_DIR / "users.json"
SETTINGS_PATH = DATA_DIR / "settings.json"
NOTIFICATIONS_PATH = DATA_DIR / "notifications.json"
MITA_CONFIG_PATH = DATA_DIR / "mita-server.json"
SUBSCRIPTION_PAGE_PATH = Path("/app/subscription.html")
MITA_LOG_PATH = DATA_DIR / "mita.log"
LOG_FORWARD_STATE_PATH = DATA_DIR / "log-forwarder-state.json"
HY2_CONFIG_PATH = Path("/hysteria-config/hysteria2.yaml")
HY2_TRAFFIC_PATH = DATA_DIR / "hysteria2-traffic.json"
HY2_GENERATION_PATH = Path("/run/hysteria2/generation")

ADMIN_PORT = 8098
SUB_PORT = 8099
HY2_AUTH_PORT = 8097
HY2_STATS_PORT = 9090
USERNAME_RE = re.compile(r"^[A-Za-z0-9_.-]{1,64}$")
HWID_RE = re.compile(r"^[A-Za-z0-9=-]{10,64}$")
DEVICE_ID_RE = re.compile(r"^[A-Fa-f0-9]{16}$")
PASSWORD_MAX_LENGTH = 256
# Placeholder shipped in config.yaml. It is public, so it must never become a live credential.
PLACEHOLDER_PASSWORD = "change-this-password"
CONTACT_EMAIL_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._%+-]*@[A-Za-z0-9.-]+$")
LOCK = threading.RLock()
RELEASE_CACHE_LOCK = threading.RLock()
RELEASE_CACHE = {}
RELEASE_CACHE_TTL = 900
LOG_DB_STATUS_LOCK = threading.RLock()
LOG_DB_STATUS = {
    "enabled": False,
    "connected": False,
    "last_error": "",
    "last_write": None,
    "rows_written": 0,
}
BACKUP_INTERVAL_SECONDS = 24 * 60 * 60
BACKUP_RETRY_SECONDS = 5 * 60
BACKUP_ROUTE_RETRY_SECONDS = 5
BACKUP_KEEP_COUNT = 30
BACKUP_MAX_UNCOMPRESSED_BYTES = 64 * 1024 * 1024
BACKUP_STATUS_LOCK = threading.RLock()
BACKUP_STATUS = {
    "enabled": False,
    "connected": False,
    "last_error": "",
    "last_backup": None,
    "last_reason": None,
    "backup_count": 0,
}


CLIENT_CATALOG_PATH = Path(__file__).with_name("clients.json")


def load_client_catalog(path=None):
    """Read the subscription client catalog shared with subscription.html and tests."""
    with (path or CLIENT_CATALOG_PATH).open("r", encoding="utf-8") as f:
        clients = json.load(f)["clients"]
    for client in clients:
        for download in client["downloads"]:
            if ("asset" in download) == ("url" in download):
                raise ValueError(f"{client['id']}: download needs exactly one of asset/url")
            if "asset" in download:
                re.compile(download["asset"])
                if not client.get("repo") or not download.get("target"):
                    raise ValueError(f"{client['id']}: GitHub download needs repo and target")
    return clients


CLIENTS = load_client_catalog()
# Allowlist for /sub/<token>/download/<client>/<target>: only these release assets are resolved.
GITHUB_DOWNLOADS = {
    client["id"]: {
        "repo": client["repo"],
        "targets": {d["target"]: d["asset"] for d in client["downloads"] if "asset" in d},
    }
    for client in CLIENTS
    if client.get("repo")
}


def public_client_catalog():
    """Catalog for the browser: no regexes or repository internals."""
    return [
        {
            "id": client["id"],
            "name": client["name"],
            "scheme": client.get("scheme"),
            "hwid": bool(client.get("hwid")),
            "xhwid_param": bool(client.get("xhwid_param")),
            "downloads": [
                {key: d[key] for key in ("os", "label", "note", "target", "url") if key in d}
                for d in client["downloads"]
            ],
        }
        for client in CLIENTS
    ]


def resolve_github_download(client_id, target_id):
    client = GITHUB_DOWNLOADS.get(client_id)
    if not client:
        raise ValueError("unknown client")
    pattern = client["targets"].get(target_id)
    if not pattern:
        raise ValueError("unknown download target")

    repo = client["repo"]
    now = time.monotonic()
    with RELEASE_CACHE_LOCK:
        cached = RELEASE_CACHE.get(repo)
        if cached and now - cached["time"] < RELEASE_CACHE_TTL:
            assets = cached["assets"]
        else:
            request = urllib.request.Request(
                f"https://api.github.com/repos/{repo}/releases/latest",
                headers={
                    "Accept": "application/vnd.github+json",
                    "User-Agent": "mita-admin",
                },
            )
            try:
                with urllib.request.urlopen(request, timeout=10) as response:
                    payload = json.load(response)
            except (urllib.error.URLError, TimeoutError, json.JSONDecodeError) as exc:
                raise RuntimeError(f"GitHub release lookup failed: {exc}") from exc

            assets = {
                str(asset.get("name", "")): str(asset.get("browser_download_url", ""))
                for asset in payload.get("assets", [])
                if asset.get("name") and asset.get("browser_download_url")
            }
            RELEASE_CACHE[repo] = {"time": now, "assets": assets}

    regex = re.compile(pattern)
    for name, url in assets.items():
        if regex.fullmatch(name):
            return url
    raise RuntimeError("matching release asset not found")


class StateError(RuntimeError):
    """Persisted state is unreadable; mutations must stop until it is restored."""


def load_json(path, default, strict=False):
    """Read JSON state. With strict=True a corrupt file raises instead of acting empty."""
    try:
        with path.open("r", encoding="utf-8") as f:
            return json.load(f)
    except FileNotFoundError:
        return default
    except (json.JSONDecodeError, UnicodeDecodeError) as exc:
        if strict:
            raise StateError(f"{path.name} is corrupt ({exc}); restore it from a backup") from exc
        return default


def write_json(path, value):
    tmp = path.with_suffix(path.suffix + ".tmp")
    with tmp.open("w", encoding="utf-8") as f:
        json.dump(value, f, ensure_ascii=False, indent=2)
        f.write("\n")
    os.chmod(tmp, 0o600)
    os.replace(tmp, path)


def utc_now():
    return datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")


def set_log_db_status(**values):
    with LOG_DB_STATUS_LOCK:
        LOG_DB_STATUS.update(values)


def get_log_db_status():
    with LOG_DB_STATUS_LOCK:
        return dict(LOG_DB_STATUS)


def parse_log_level(line):
    match = re.match(r"^(TRACE|DEBUG|INFO|WARN|WARNING|ERROR|FATAL)\b", line.strip(), re.IGNORECASE)
    if not match:
        return None
    level = match.group(1).upper()
    return "WARN" if level == "WARNING" else level


def ensure_log_table(conn):
    with conn.cursor() as cur:
        cur.execute(
            """
            CREATE TABLE IF NOT EXISTS mita_logs (
                id BIGSERIAL PRIMARY KEY,
                created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
                level TEXT,
                message TEXT NOT NULL
            )
            """
        )
    conn.commit()


def read_log_forward_state():
    state = load_json(LOG_FORWARD_STATE_PATH, {})
    try:
        return max(0, int(state.get("offset", 0)))
    except (TypeError, ValueError):
        return 0


def write_log_forward_state(offset):
    write_json(LOG_FORWARD_STATE_PATH, {"offset": int(offset)})


def log_db_worker():
    if psycopg2 is None:
        set_log_db_status(last_error="psycopg2 is not installed")
        return

    offset = read_log_forward_state()
    conn = None
    active_dsn = None

    while True:
        settings = get_settings()
        dsn = str(settings.get("postgres_dsn", "") or "").strip()
        set_log_db_status(enabled=bool(dsn))

        if not dsn:
            if conn is not None:
                try:
                    conn.close()
                except Exception:
                    pass
                conn = None
            active_dsn = None
            set_log_db_status(connected=False, last_error="")
            time.sleep(2)
            continue

        route = (dsn, settings.get("postgres_outbound") or "")
        if active_dsn != route:  # reconnect when the DSN or the outbound changes
            if conn is not None:
                try:
                    conn.close()
                except Exception:
                    pass
            conn = None
            active_dsn = route

        try:
            if conn is None or conn.closed:
                conn = pg_connect(dsn)
                conn.autocommit = False
                ensure_log_table(conn)
                set_log_db_status(connected=True, last_error="")

            if not MITA_LOG_PATH.exists():
                time.sleep(1)
                continue

            size = MITA_LOG_PATH.stat().st_size
            if offset > size:
                offset = 0

            batch = []
            next_offset = offset
            with MITA_LOG_PATH.open("rb") as f:
                f.seek(offset)
                while len(batch) < 200:
                    raw = f.readline()
                    if not raw:
                        break
                    next_offset = f.tell()
                    line = raw.decode("utf-8", errors="replace").rstrip("\r\n")
                    if line:
                        batch.append((parse_log_level(line), line))

            if not batch:
                time.sleep(1)
                continue

            with conn.cursor() as cur:
                cur.executemany(
                    "INSERT INTO mita_logs (level, message) VALUES (%s, %s)",
                    batch,
                )
            conn.commit()
            offset = next_offset
            write_log_forward_state(offset)

            status = get_log_db_status()
            set_log_db_status(
                connected=True,
                last_error="",
                last_write=utc_now(),
                rows_written=int(status.get("rows_written", 0)) + len(batch),
            )
        except Exception as exc:
            set_log_db_status(connected=False, last_error=db_error_text(exc, dsn))
            if conn is not None:
                try:
                    conn.rollback()
                    conn.close()
                except Exception:
                    pass
            conn = None
            time.sleep(5)


def set_backup_status(**values):
    with BACKUP_STATUS_LOCK:
        BACKUP_STATUS.update(values)


def get_backup_status():
    with BACKUP_STATUS_LOCK:
        return dict(BACKUP_STATUS)


def build_backup_archive():
    """Snapshot persistent operational data, excluding logs and Unix sockets.

    The archive stores credentials and must be treated as confidential.
    """
    names = ("users.json", "settings.json", "mita-server.json", "hysteria2-traffic.json")
    files = []
    total = 0
    with LOCK:
        for name in names:
            path = DATA_DIR / name
            if not path.exists():
                if name in ("users.json", "settings.json"):
                    raise RuntimeError(f"backup required file missing: {name}")
                continue
            if not path.is_file() or path.is_symlink():
                raise RuntimeError(f"unsafe backup path: {name}")
            data = path.read_bytes()
            total += len(data)
            if total > BACKUP_MAX_UNCOMPRESSED_BYTES:
                raise RuntimeError("backup exceeds maximum uncompressed size")
            files.append((name, data))

        metrics_root = DATA_DIR / "mita-state"
        if metrics_root.is_symlink():
            raise RuntimeError("backup cannot include symlinked metrics")
        if metrics_root.is_dir():
            for path in sorted(metrics_root.rglob("*")):
                if path.is_symlink():
                    raise RuntimeError("backup cannot include symlinks")
                if path.is_dir():
                    continue
                if not path.is_file():
                    raise RuntimeError("backup contains unsupported file")
                name = path.relative_to(DATA_DIR).as_posix()
                data = path.read_bytes()
                total += len(data)
                if total > BACKUP_MAX_UNCOMPRESSED_BYTES:
                    raise RuntimeError("backup exceeds maximum uncompressed size")
                files.append((name, data))

    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w:gz") as archive:
        for name, data in files:
            info = tarfile.TarInfo(name=name)
            info.mode = 0o600
            info.size = len(data)
            archive.addfile(info, io.BytesIO(data))
    payload = buffer.getvalue()
    return payload, [name for name, _ in files], hashlib.sha256(payload).hexdigest()


# libpq timeouts: a stalled transfer (lost packets, an MTU black hole on the path)
# fails within about a minute with a real error instead of hanging for many minutes.
PG_CONNECT_OPTIONS = {
    "connect_timeout": 8,
    "keepalives": 1, "keepalives_idle": 30, "keepalives_interval": 10, "keepalives_count": 3,
    "tcp_user_timeout": 60000,  # ms of unacknowledged data before the connection is dropped
}


PG_FORWARD_PORT = 1179  # sing-box loopback port forwarding to the database through an outbound


class PgRouteError(Exception):
    """The database connection is set to go through an outbound that is not available."""


def parse_pg_dsn(dsn):
    """host/port/hostaddr of a libpq connection string (URI or key=value)."""
    dsn = dsn.strip()
    params = {}
    if re.match(r"postgres(ql)?://", dsn):
        parsed = urllib.parse.urlsplit(dsn)
        netloc = parsed.netloc.rsplit("@", 1)[-1]
        if netloc.startswith("["):  # [IPv6]:port
            host, _, rest = netloc[1:].partition("]")
            port = rest.lstrip(":")
        else:
            host, _, port = netloc.rpartition(":") if netloc.count(":") == 1 else (netloc, "", "")
        params.update(host=urllib.parse.unquote(host), port=port)
        for key, values in urllib.parse.parse_qs(parsed.query).items():
            params[key] = values[-1]
    else:
        for match in re.finditer(r"(\w+)\s*=\s*('(?:[^'\\]|\\.)*'|\S+)", dsn):
            value = match.group(2)
            params[match.group(1)] = value[1:-1].replace("\\'", "'") if value.startswith("'") else value
    return params


def pg_forward_target(dsn):
    """(host, port) of the database in a DSN, for the sing-box port forward."""
    params = parse_pg_dsn(dsn or "")
    host = str(params.get("hostaddr") or params.get("host") or "").strip()
    if not host or "," in host or host.startswith("/"):
        raise ValueError("connecting through an outbound needs one TCP host in the PostgreSQL connection")
    try:
        port = int(params.get("port") or 5432)
    except ValueError as exc:
        raise ValueError("the PostgreSQL port is not a number") from exc
    if not 1 <= port <= 65535:
        raise ValueError("the PostgreSQL port must be between 1 and 65535")
    return host, port


def pg_connect(dsn, direct=False):
    """Connect to PostgreSQL, through the chosen outbound when one is set.

    Through an outbound, libpq connects to the local sing-box forward (hostaddr/port)
    while still using the DSN host name for TLS verification.
    """
    via = "" if direct else (get_settings().get("postgres_outbound") or "")
    if not via:
        return psycopg2.connect(dsn, **PG_CONNECT_OPTIONS)
    if not SING_BOX.running():
        raise PgRouteError(f"awgm-box is not running, so the PostgreSQL connection through {via!r} is unavailable")
    return psycopg2.connect(dsn, hostaddr="127.0.0.1", port=PG_FORWARD_PORT, **PG_CONNECT_OPTIONS)


def db_error_text(exc, dsn):
    """A driver error for the admin panel: type and first line, never the DSN or password."""
    if isinstance(exc, PgRouteError):
        return str(exc)
    driver_error = getattr(psycopg2, "Error", None)
    if not (isinstance(driver_error, type) and isinstance(exc, driver_error)):
        return type(exc).__name__  # anything else may carry secrets in its text
    text = (str(exc).strip().splitlines() or [""])[0][:300]
    secrets_in_dsn = [dsn]
    try:
        if urllib.parse.urlsplit(dsn).password:
            secrets_in_dsn.append(urllib.parse.unquote(urllib.parse.urlsplit(dsn).password))
    except ValueError:
        pass
    match = re.search(r"password\s*=\s*('(?:[^'\\]|\\.)*'|\S+)", dsn)
    if match:
        secrets_in_dsn.append(match.group(1).strip("'"))
    for secret in filter(None, secrets_in_dsn):
        text = text.replace(secret, "***")
    return f"{type(exc).__name__}: {text}" if text else type(exc).__name__


def save_postgres_backup(dsn, reason="scheduled"):
    """Persist an atomic compressed snapshot and enforce bounded retention."""
    if psycopg2 is None:
        raise RuntimeError("psycopg2 is not installed")
    payload, names, digest = build_backup_archive()
    with contextlib.closing(pg_connect(dsn)) as connection:
        # Explicit commit/rollback instead of `with connection:`: when the server drops
        # the connection mid-transaction, the context manager's rollback raises
        # InterfaceError ("connection already closed") and hides the real error.
        try:
            with connection.cursor() as cur:
                cur.execute("""
                    CREATE TABLE IF NOT EXISTS mita_backups (
                        id BIGSERIAL PRIMARY KEY,
                        created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
                        reason TEXT NOT NULL,
                        file_names JSONB NOT NULL,
                        checksum_sha256 TEXT NOT NULL,
                        payload BYTEA NOT NULL
                    )
                """)
                cur.execute(
                    """
                    INSERT INTO mita_backups (reason, file_names, checksum_sha256, payload)
                    VALUES (%s, %s::jsonb, %s, %s)
                    """,
                    (reason, json.dumps(names), digest, psycopg2.Binary(payload)),
                )
                cur.execute(
                    """
                    DELETE FROM mita_backups
                    WHERE id NOT IN (
                        SELECT id FROM mita_backups ORDER BY created_at DESC, id DESC LIMIT %s
                    )
                    """,
                    (BACKUP_KEEP_COUNT,),
                )
                cur.execute("SELECT COUNT(*) FROM mita_backups")
                count = int(cur.fetchone()[0])
            connection.commit()
        except Exception:
            try:
                connection.rollback()
            except Exception:
                pass  # the connection is already gone; keep the original error
            raise
    return {"reason": reason, "file_names": names, "sha256": digest, "count": count}


RESTORE_MARKER = ".restore-in-progress"
RESTORE_STAGE = ".restore-staging"
RESTORE_FILES = {"users.json", "settings.json", "mita-server.json", "options.json",
                 "mita-state", "hysteria2-traffic.json"}


@contextlib.contextmanager
def data_directory_lock():
    DATA_DIR.mkdir(parents=True, exist_ok=True)
    descriptor = os.open(DATA_DIR, os.O_RDONLY | os.O_DIRECTORY)
    try:
        fcntl.flock(descriptor, fcntl.LOCK_EX | fcntl.LOCK_NB)
        yield descriptor
    except BlockingIOError as exc:
        raise StateError("another process is preparing the data directory") from exc
    finally:
        os.close(descriptor)


def cleanup_interrupted_restore():
    paths = list(DATA_DIR.iterdir())
    if any(path.name not in RESTORE_FILES | {RESTORE_MARKER, RESTORE_STAGE} for path in paths):
        raise ValueError("interrupted restore contains unrelated files; use a new data volume")
    for path in paths:
        if path.name == RESTORE_MARKER:
            continue
        if path.is_dir() and not path.is_symlink():
            shutil.rmtree(path)
        else:
            path.unlink()


def restore_backup_archive(payload, checksum, dsn=None):
    if hashlib.sha256(payload).hexdigest() != checksum:
        raise ValueError("backup checksum mismatch")
    with data_directory_lock() as descriptor:
        marker = DATA_DIR / RESTORE_MARKER
        if marker.exists():
            cleanup_interrupted_restore()
        elif any(DATA_DIR.iterdir()):
            raise ValueError("restore requires an empty data directory")
        else:
            marker.touch(mode=0o600, exist_ok=False)
            os.fsync(descriptor)
        try:
            install_backup_archive(payload, dsn)
            (DATA_DIR / RESTORE_STAGE).rmdir()
            os.fsync(descriptor)
        except Exception:
            cleanup_interrupted_restore()
            marker.unlink()
            raise
        marker.unlink()
        os.fsync(descriptor)


def install_backup_archive(payload, dsn):
    """Restore into an unused data directory while the server is stopped."""
    json_types = {
        "users.json": list,
        "settings.json": dict,
        "mita-server.json": dict,
        "options.json": dict,
        "hysteria2-traffic.json": dict,
    }
    root = DATA_DIR / RESTORE_STAGE
    root.mkdir(mode=0o700)
    seen = set()
    total = 0
    with tarfile.open(fileobj=io.BytesIO(payload), mode="r|gz") as archive:
        for member in archive:
            name = member.name
            parts = name.split("/")
            if (name in seen or not member.isfile()
                    or any(part in ("", ".", "..") for part in parts)
                    or (name not in json_types
                        and not (parts[0] == "mita-state" and len(parts) > 1))):
                raise ValueError("backup contains an unsupported or duplicate path")
            seen.add(name)
            total += member.size
            if total > BACKUP_MAX_UNCOMPRESSED_BYTES:
                raise ValueError("backup exceeds maximum uncompressed size")
            data = archive.extractfile(member).read()
            if name in json_types:
                value = json.loads(data)
                if not isinstance(value, json_types[name]):
                    raise ValueError("backup contains invalid JSON state")
                if name == "settings.json" and dsn is not None:
                    value["postgres_dsn"] = dsn
                    data = json.dumps(value, ensure_ascii=False, indent=2).encode("utf-8")
            path = root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            with path.open("xb") as file:
                file.write(data)
            path.chmod(0o600)
    if not {"users.json", "settings.json"} <= seen:
        raise ValueError("backup is missing required state")

    for path in root.iterdir():
        path.rename(DATA_DIR / path.name)


def restore_postgres_backup(dsn, backup_id):
    if psycopg2 is None:
        raise RuntimeError("psycopg2 is not installed")
    with contextlib.closing(pg_connect(dsn, direct=True)) as connection:
        with connection.cursor() as cur:
            cur.execute(
                """
                SELECT id, checksum_sha256, payload FROM mita_backups
                WHERE (%s::bigint IS NULL OR id = %s)
                ORDER BY created_at DESC, id DESC LIMIT 1
                """,
                (backup_id, backup_id),
            )
            record = cur.fetchone()
    if record is None:
        raise ValueError("no matching PostgreSQL backup")
    identifier, checksum, payload = record
    restore_backup_archive(bytes(payload), checksum, dsn)
    return identifier


def backup_db_worker():
    """Back up on every server start, then every 24h; retry failed jobs."""
    if psycopg2 is None:
        set_backup_status(last_error="psycopg2 is not installed")
        return
    active_dsn = None
    next_backup_at = 0.0
    reason = "startup"
    while True:
        current = get_settings()
        dsn = str(current.get("postgres_dsn", "") or "").strip()
        route = (dsn, current.get("postgres_outbound") or "")
        set_backup_status(enabled=bool(dsn))
        if not dsn:
            active_dsn = None
            next_backup_at = 0.0
            reason = "startup"
            set_backup_status(connected=False, last_error="")
            time.sleep(30)
            continue
        if route != active_dsn:  # a new DSN or outbound: back up right away
            active_dsn = route
            next_backup_at = 0.0
            reason = "startup"
            set_backup_status(connected=False, last_error="")
        remaining = next_backup_at - time.monotonic()
        if remaining > 0:
            time.sleep(min(60.0, remaining))
            continue
        try:
            result = save_postgres_backup(dsn, reason)
            set_backup_status(
                connected=True,
                last_error="",
                last_backup=utc_now(),
                last_reason=result["reason"],
                backup_count=result["count"],
            )
            next_backup_at = time.monotonic() + BACKUP_INTERVAL_SECONDS
            reason = "scheduled"
        except Exception as exc:
            # Do not print exception details or the DSN: backup contains secrets.
            set_backup_status(connected=False, last_error=db_error_text(exc, dsn))
            # On startup the backup worker can reach this point before awgm-box is ready.
            delay = BACKUP_ROUTE_RETRY_SECONDS if isinstance(exc, PgRouteError) else BACKUP_RETRY_SECONDS
            next_backup_at = time.monotonic() + delay
        time.sleep(1)


def migrate_users():
    users = get_users()
    changed = False
    for user in users:
        if "proxy_outbound" in user:
            user.pop("proxy_outbound")
            changed = True
        if "legacy_enabled" not in user:
            user["legacy_enabled"] = True
            changed = True
        if "device_limit" not in user:
            user["device_limit"] = 0
            changed = True
        if "devices" not in user or not isinstance(user.get("devices"), list):
            user["devices"] = []
            changed = True
        for device in user["devices"]:
            if "first_seen" not in device:
                device["first_seen"] = device.get("last_seen") or utc_now()
                changed = True
            if "last_seen" not in device:
                device["last_seen"] = device["first_seen"]
                changed = True
    if changed:
        write_json(USERS_PATH, users)


def normalize_base_url(value):
    value = str(value or "").strip().rstrip("/")
    parsed = urllib.parse.urlsplit(value)
    if (
        parsed.scheme not in ("http", "https")
        or not parsed.hostname
        or parsed.username is not None
        or parsed.password is not None
        or parsed.query
        or parsed.fragment
        or any(character.isspace() for character in value)
    ):
        raise ValueError("subscription_base_url must be an http(s) URL without credentials, query or fragment")
    try:
        _ = parsed.port  # Reject malformed port values before persisting.
    except ValueError as exc:
        raise ValueError("invalid subscription_base_url port") from exc
    return value


def normalize_contact_email(value):
    """Validate the optional public contact address before saving or displaying it."""
    if not isinstance(value, str):
        raise ValueError("invalid contact_email")
    address = value.strip()
    if not address:
        return ""
    if len(address) > 254 or not CONTACT_EMAIL_RE.fullmatch(address):
        raise ValueError("invalid contact_email")
    local, domain = address.rsplit("@", 1)
    if (
        len(local) > 64
        or local.startswith(".")
        or local.endswith(".")
        or ".." in local
        or len(domain) > 253
    ):
        raise ValueError("invalid contact_email")
    labels = domain.split(".")
    if len(labels) < 2 or any(
        not label or len(label) > 63 or label.startswith("-") or label.endswith("-")
        for label in labels
    ) or not labels[-1].isalpha() or len(labels[-1]) < 2:
        raise ValueError("invalid contact_email")
    return address


def initialize():
    with data_directory_lock():
        if (DATA_DIR / RESTORE_MARKER).exists():
            raise StateError("restore was interrupted; rerun the restore command before starting Mita")
        initialize_state()


def env_public_port():
    try:
        port = int(os.environ.get("MITA_PUBLIC_PORT", "2022"))
    except ValueError as exc:
        raise StateError("MITA_PUBLIC_PORT must be an integer between 1 and 65535") from exc
    if not 1 <= port <= 65535:
        raise StateError("MITA_PUBLIC_PORT must be an integer between 1 and 65535")
    return port


def mieru_listen_ports():
    ports = {}
    for value in os.environ.get("MITA_MIERU_LISTEN_PORTS", "2022").split(","):
        value = value.strip()
        if not re.fullmatch(r"[0-9]{1,5}", value) or not 1 <= int(value) <= 65535:
            raise StateError("MITA_MIERU_LISTEN_PORTS must be a comma-separated list of TCP ports")
        ports[int(value)] = None
    return ports.keys()


def env_hysteria_port():
    try:
        port = int(os.environ.get("MITA_HY2_PORT", "443"))
    except ValueError as exc:
        raise StateError("MITA_HY2_PORT must be an integer between 1 and 65535") from exc
    if not 1 <= port <= 65535:
        raise StateError("MITA_HY2_PORT must be an integer between 1 and 65535")
    return port


def initialize_state():
    if not USERS_PATH.exists():
        # A first account so clients can connect right away; its password is random.
        write_json(USERS_PATH, [{
            "username": "change-me",
            "password": secrets.token_urlsafe(24),
            "allow_private_ip": False,
            "allow_loopback_ip": False,
            "token": secrets.token_urlsafe(24),
            "legacy_enabled": True,
            "device_limit": 0,
            "devices": [],
        }])

    migrate_users()
    for user in get_users():
        if user.get("password") == PLACEHOLDER_PASSWORD:
            print(
                f"[init] WARNING: user '{user['username']}' still uses the public placeholder password; "
                "reset it in the admin UI",
                flush=True,
            )

    if not SETTINGS_PATH.exists():
        write_json(SETTINGS_PATH, {
            "public_mieru_host": os.environ.get("MITA_PUBLIC_HOST", "localhost").strip() or "localhost",
            "public_mieru_port": env_public_port(),
            "subscription_base_url": os.environ.get("MITA_SUBSCRIPTION_BASE_URL", "http://localhost:8099").rstrip("/"),
            "log_level": "INFO",
            "prefer_ipv4": True,
            "default_allow_private_ip": False,
            "default_allow_loopback_ip": False,
            "postgres_dsn": os.environ.get("MITA_POSTGRES_DSN", "").strip(),
            "contact_email": "",
            "hysteria2_enabled": False,
            "hysteria2_host": os.environ.get("MITA_HY2_HOST", "").strip(),
            "hysteria2_port": env_hysteria_port(),
            "hysteria2_sni": "",
        })

    settings = get_settings()
    if not settings.get("hysteria2_auth_secret") or not settings.get("hysteria2_stats_secret"):
        settings["hysteria2_auth_secret"] = settings.get("hysteria2_auth_secret") or secrets.token_urlsafe(32)
        settings["hysteria2_stats_secret"] = settings.get("hysteria2_stats_secret") or secrets.token_urlsafe(32)
        write_json(SETTINGS_PATH, settings)
    moved = migrate_legacy_sing_box(settings)
    if migrate_to_router(settings) or moved:
        write_json(SETTINGS_PATH, settings)
        print("[init] routing settings moved to the sing-box router model", flush=True)

    rebuild_mita_config()


class MitaReloadError(RuntimeError):
    """Raised when a configuration change could not be applied to mita."""


def persist_and_reload(path, updated, previous):
    """Commit state only if mita accepts the corresponding configuration.

    Caller must hold LOCK through the full read/modify/write/reload sequence.
    """
    try:
        write_json(path, updated)
    except OSError as exc:  # os.replace is atomic, so the previous file is intact.
        raise MitaReloadError(f"unable to save {path.name}: {exc}") from exc
    ok, output = reload_mita()
    if ok:
        return output
    try:
        write_json(path, previous)
    except OSError as exc:
        raise MitaReloadError(
            f"{output or 'mita reload failed'}; rollback of {path.name} also failed: {exc}"
        ) from exc
    # Restore the on-disk mita configuration and retry applying the old state.
    reload_mita()
    raise MitaReloadError(output or "mita reload failed")


def get_users():
    users = load_json(USERS_PATH, [], strict=True)
    if not isinstance(users, list) or not all(
        isinstance(u, dict) and isinstance(u.get("username"), str) for u in users
    ):
        raise StateError(f"{USERS_PATH.name} has an invalid structure; restore it from a backup")
    return users


def get_settings():
    settings = load_json(SETTINGS_PATH, {}, strict=True)
    if not isinstance(settings, dict):
        raise StateError(f"{SETTINGS_PATH.name} has an invalid structure; restore it from a backup")
    return settings


def parse_bool(body, key, default):
    """Accept only real JSON booleans so "false" can never enable a permission."""
    if key not in body:
        return default
    value = body[key]
    if not isinstance(value, bool):
        raise ValueError(f"{key} must be true or false")
    return value


def parse_int(body, key, default, minimum, maximum):
    if key not in body:
        return default
    value = body[key]
    if isinstance(value, str) and value.strip().isdigit():
        value = int(value.strip())
    if isinstance(value, bool) or not isinstance(value, int):
        raise ValueError(f"{key} must be an integer")
    if value < minimum or value > maximum:
        raise ValueError(f"{key} must be between {minimum} and {maximum}")
    return value


def parse_password(body):
    """Return (password, generated) from an optional "password" field."""
    value = body.get("password")
    if value is None or value == "":
        password = secrets.token_urlsafe(24)
        return password, password
    if not isinstance(value, str):
        raise ValueError("password must be a string")
    if value == PLACEHOLDER_PASSWORD:
        raise ValueError("this placeholder password is public; choose another one")
    if len(value) > PASSWORD_MAX_LENGTH or any(ord(c) < 32 or ord(c) == 127 for c in value):
        raise ValueError(f"password must be at most {PASSWORD_MAX_LENGTH} printable characters")
    return value, ""


def normalize_egress_domain(value, wildcard=False):
    if not isinstance(value, str):
        raise ValueError("domain or proxy host must be a string")
    if wildcard and value == "*":
        return value
    value = value.lower().removesuffix(".")
    labels = value.split(".")
    if len(value) > 253 or any(
        not re.fullmatch(r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?", label)
        for label in labels
    ):
        raise ValueError("invalid domain or proxy host (use ASCII or punycode)")
    return value


# Per-rule limit for admin-defined domain lists (each rule holds one list).
EGRESS_RULE_DESTINATION_LIMIT = 4096
EGRESS_RULE_NAME_MAX = 64


def strip_domain_wildcard(value):
    if isinstance(value, str):
        value = value.strip()
        if value.startswith("*."):
            return value[2:]
        if value.startswith(".") and len(value) > 1:
            return value[1:]
    return value


def normalize_egress(value, *, destination_limit=EGRESS_RULE_DESTINATION_LIMIT, extra_proxy_names=()):
    """Validate the supported subset of Mita's native egress schema.

    Rules may carry an optional admin-facing "name"; build_mita_config strips it.
    extra_proxy_names are outbounds defined elsewhere (the built-in sing-box) that
    rules may reference.
    """
    def object_fields(item, allowed, label):
        if not isinstance(item, dict) or set(item) - allowed:
            raise ValueError(f"{label}: invalid object or unknown field")

    def items(item, key, limit):
        values = item.get(key, [])
        if not isinstance(values, list) or len(values) > limit:
            raise ValueError(f"{key} must be an array with at most {limit} entries")
        return values

    object_fields(value, {"proxies", "rules"}, "Outbound")
    proxies = []
    names = set()
    for proxy in items(value, "proxies", 32):
        object_fields(proxy, {"name", "protocol", "host", "port", "socks5Authentication"}, "Proxy")
        name = proxy.get("name")
        if not valid_outbound_name(name) or name in names:
            raise ValueError("proxy names must be valid and unique")
        names.add(name)
        protocol = "SOCKS5_PROXY_PROTOCOL"
        if proxy.get("protocol", protocol) != protocol:
            raise ValueError("Mita outbound supports only SOCKS5")
        port = proxy.get("port")
        if type(port) is not int or not 1 <= port <= 65535:
            raise ValueError("proxy port must be an integer between 1 and 65535")
        host = proxy.get("host")
        if not isinstance(host, str):
            raise ValueError("proxy host must be a string")
        try:
            host = str(ipaddress.ip_address(host))
        except ValueError:
            host = normalize_egress_domain(host)
        entry = {"name": name, "protocol": protocol, "host": host, "port": port}
        if "socks5Authentication" in proxy:
            auth = proxy["socks5Authentication"]
            object_fields(auth, {"user", "password"}, "SOCKS5 authentication")
            for key in ("user", "password"):
                field = auth.get(key)
                if not isinstance(field, str) or not field or len(field.encode("utf-8", errors="replace")) > 255 or any(
                    ord(char) < 32 or ord(char) == 127 or 0xD800 <= ord(char) <= 0xDFFF for char in field
                ):
                    raise ValueError("SOCKS5 credentials must be 1 to 255 UTF-8 bytes without control characters")
            entry["socks5Authentication"] = auth.copy()
        proxies.append(entry)

    rules = []
    for rule in items(value, "rules", 128):
        object_fields(rule, {"name", "domainNames", "ipRanges", "geoUrls", "action", "proxyNames"}, "Rule")
        rule_name = rule.get("name", "")
        if not isinstance(rule_name, str) or len(rule_name.strip()) > EGRESS_RULE_NAME_MAX or any(
            ord(char) < 32 or ord(char) == 127 for char in rule_name
        ):
            raise ValueError(f"list names must be at most {EGRESS_RULE_NAME_MAX} characters without control characters")
        rule_name = rule_name.strip()
        # A domain already covers its subdomains, so "*.ru" and ".ru" mean the same as "ru".
        domains = list(dict.fromkeys(
            normalize_egress_domain(strip_domain_wildcard(v), wildcard=True)
            for v in items(rule, "domainNames", destination_limit)))
        ranges = []
        for value in items(rule, "ipRanges", destination_limit):
            if not isinstance(value, str) or (value != "*" and "/" not in value):
                raise ValueError("IP ranges must be CIDR strings or *")
            ranges.append("*" if value == "*" else str(ipaddress.ip_network(value, strict=False)))
        geo_urls = normalize_geo_urls(rule["geoUrls"]) if "geoUrls" in rule else []
        if not domains and not ranges and not geo_urls:
            raise ValueError("each rule needs a domain, an IP range or a GitHub list")
        action = rule.get("action")
        if action not in ("PROXY", "DIRECT", "REJECT"):
            raise ValueError("rule action must be PROXY, DIRECT, or REJECT")
        references = items(rule, "proxyNames", 32)
        if action == "PROXY":
            if not references:
                raise ValueError("PROXY rule must reference defined proxies")
            for ref in references:
                if not isinstance(ref, str) or (ref not in names and ref not in extra_proxy_names):
                    label = f" {rule_name!r}" if rule_name else ""
                    raise ValueError(f"rule{label} uses outbound {ref!r}, which is not defined")
        elif references:
            raise ValueError("only PROXY rules may reference proxies")
        entry = {"domainNames": domains, "ipRanges": ranges, "action": action, "proxyNames": references}
        if geo_urls:
            entry["geoUrls"] = geo_urls
        if rule_name:
            entry = {"name": rule_name, **entry}
        rules.append(entry)
    return {"proxies": proxies, "rules": rules}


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
    tls = _link_tls({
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
        outbound["transport"] = xhttp_transport(proxy.get("xhttp-opts") or {})
        return outbound
    if network not in ("tcp", "ws", "grpc", "httpupgrade"):
        raise ValueError("unsupported Clash transport")
    ws = proxy.get("ws-opts") or {}
    grpc = proxy.get("grpc-opts") or {}
    upgrade = proxy.get("http-upgrade-opts") or {}
    transport = _link_transport({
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
    tls = _link_tls({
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
        outbound["transport"] = xhttp_transport({
            **(options.get("extra") or {}), **{key: val for key, val in options.items() if key != "extra"},
        })
        return
    if network not in ("ws", "grpc", "httpupgrade"):
        raise ValueError("unsupported Xray transport")
    options = stream.get(f"{network}Settings") or {}
    if network == "grpc" and (options.get("multiMode") or options.get("authority")):
        raise ValueError("unsupported Xray gRPC multiMode or authority")
    transport = _link_transport({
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
                text = _b64decode(text)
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
                validate_sing_box_outbound(outbound)
            else:
                outbound, name = parse_outbound_config(entry)
                if isinstance(entry, dict):
                    name = entry.get("tag")
            validate_subscription_outbound(outbound)
        except (ValueError, TypeError, AttributeError, OverflowError, RecursionError):
            skipped += 1
            continue
        name = name if isinstance(name, str) and name.strip() else outbound.get("server") or outbound["type"]
        servers.append({
            # The selector keeps hashing the raw name, so bindings saved earlier still match.
            "name": display_name(name, 160) or outbound.get("server") or outbound["type"],
            "selector": hashlib.sha256(json.dumps([name, outbound["type"]]).encode()).hexdigest(),
            "groups": [index for index, children in enumerate(group_servers) if name in children],
            "config": outbound,
        })
    if not servers:
        raise ValueError("subscription contains no supported concrete servers")
    return {"servers": servers, "groups": [display_name(name, 160) or name[:160] for name in group_names],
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
               "checked_at": utc_now(), "error": ""}
    server_name = value.get("server_name")
    if server_name is not None:
        if (not isinstance(server_name, str) or not 1 <= len(server_name) <= 160
                or server_name != server_name.strip() or not is_display_text(server_name)):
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
    with LOCK:
        pending = [entry for entry in outbound_entries(get_settings())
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
    with LOCK:
        if stop_event is not None and stop_event.is_set():
            return
        previous = get_settings()
        updated = copy.deepcopy(previous)
        changed = False
        checked_at = utc_now()
        for candidate in outbound_entries(updated):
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
                apply_routing(updated, previous)
                return
            except (ValueError, OSError, StateError):
                for candidate, old in zip(outbound_entries(updated), outbound_entries(previous)):
                    if candidate["outbound"] != old["outbound"]:
                        candidate["outbound"] = old["outbound"]
                        candidate["subscription"]["error"] = "Could not apply the updated server configuration"
        if updated != previous:
            write_json(SETTINGS_PATH, updated)


def subscription_refresh_worker(stop_event):
    delay = 30
    while not stop_event.wait(delay):
        try:
            refresh_outbound_subscriptions(stop_event)
        except (KeyError, TypeError, ValueError, OSError, StateError):
            print("[web] outbound subscription refresh could not finish", flush=True)
        delay = 5 * 60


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


GEO_REFRESH_INTERVAL = 24 * 60 * 60
GEO_MAX_BYTES = 4 * 1024 * 1024
GEO_DESTINATION_LIMIT = 16384


class NoGeoRedirects(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        # A repository URL must not turn into a request to another service.
        return None


# Categories by name ("geosite:youtube", "geoip:telegram") come from MetaCubeX's
# meta-rules-dat, whose "sing" branch has one sing-box source rule set per category.
GEO_CATEGORY_URL = "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/sing/geo/{kind}/{name}.json"
GEO_CATEGORY_RE = re.compile(r"(geosite|geoip):([a-z0-9][a-z0-9_.!@-]{0,99})")
GEO_LISTS_PER_POLICY = 8


def geo_label(url):
    """Show a category URL as geosite:name / geoip:name, anything else as the URL."""
    for kind in ("geosite", "geoip"):
        prefix, suffix = GEO_CATEGORY_URL.format(kind=kind, name="\0").split("\0")
        if url.startswith(prefix) and url.endswith(suffix):
            return f"{kind}:{url[len(prefix):-len(suffix)]}"
    return url


def normalize_geo_urls(urls):
    if not isinstance(urls, list) or len(urls) > GEO_LISTS_PER_POLICY:
        raise ValueError(f"provide up to {GEO_LISTS_PER_POLICY} GeoSite / GeoIP categories or GitHub links")
    normalized = []
    for url in urls:
        if not isinstance(url, str) or len(url) > 2048:
            raise ValueError("invalid GitHub Geo URL")
        if not url.strip().lower().startswith(("http://", "https://")):
            match = GEO_CATEGORY_RE.fullmatch(url.strip().lower())
            if not match or match.group(2) in (".", ".."):
                raise ValueError(f"{url.strip()!r} is not a category: use geosite:<name>, geoip:<name> or a GitHub link")
            normalized.append(GEO_CATEGORY_URL.format(kind=match.group(1), name=match.group(2)))
            continue
        parsed = urllib.parse.urlsplit(url.strip())
        parts = parsed.path.split("/")[1:]
        if (parsed.scheme != "https" or parsed.query or parsed.fragment
                or not all(re.fullmatch(r"[A-Za-z0-9_.!@-]+", part) and part not in (".", "..")
                           for part in parts)):
            raise ValueError("use an HTTPS GitHub link to a source JSON file")
        if parsed.netloc == "github.com" and len(parts) >= 5 and parts[2] == "blob":
            parts.pop(2)
        elif parsed.netloc != "raw.githubusercontent.com":
            raise ValueError("use github.com/.../blob/... or raw.githubusercontent.com")
        if len(parts) < 4 or not parts[-1].lower().endswith(".json"):
            raise ValueError("Geo links must point to a source .json file")
        normalized.append("https://raw.githubusercontent.com/" + "/".join(parts))
    return list(dict.fromkeys(normalized))


GEO_RULE_SET_VERSIONS = (1, 2, 3)
GEO_DOMAIN_KEYS = ("domain", "domain_suffix", "domain_keyword", "domain_regex")


def validate_rule_set(source, label):
    """Light check of a sing-box *source* rule set; sing-box validates the rest on start."""
    if (not isinstance(source, dict) or type(source.get("version")) is not int
            or source["version"] not in GEO_RULE_SET_VERSIONS
            or not isinstance(source.get("rules"), list) or not source["rules"]
            or not all(isinstance(rule, dict) for rule in source["rules"])):
        raise ValueError(f"{label} is not a sing-box source rule set (version 1-3 with rules)")
    return source


def rule_set_counts(source):
    """Entry counts per kind for the admin UI."""
    counts = {"domains": 0, "ip_ranges": 0}
    stack = list(source.get("rules", []))
    while stack:
        rule = stack.pop()
        stack.extend(r for r in rule.get("rules", []) if isinstance(r, dict))
        for key, value in rule.items():
            size = len(value) if isinstance(value, list) else 1 if isinstance(value, str) else 0
            if key in GEO_DOMAIN_KEYS:
                counts["domains"] += size
            elif key == "ip_cidr":
                counts["ip_ranges"] += size
    return counts


def fetch_geo_json(item):
    """Download a sing-box source rule set: a MetaCubeX category or a GitHub link."""
    url = normalize_geo_urls([item])[0]
    opener = urllib.request.build_opener(NoGeoRedirects())
    try:
        with opener.open(url, timeout=8) as response:
            payload = response.read(GEO_MAX_BYTES + 1)
    except urllib.error.HTTPError as exc:
        hint = " (no such category?)" if exc.code == 404 else ""
        raise ValueError(f"could not download {geo_label(url)}: HTTP {exc.code}{hint}") from exc
    except (OSError, ValueError, HTTPException) as exc:
        raise ValueError(f"could not download {geo_label(url)}") from exc
    if len(payload) > GEO_MAX_BYTES:
        raise ValueError(f"{geo_label(url)} exceeds {GEO_MAX_BYTES // (1024 * 1024)} MiB")
    try:
        source = json.loads(payload)
    except (ValueError, RecursionError) as exc:
        raise ValueError(f"{geo_label(url)} is not valid JSON") from exc
    return validate_rule_set(source, geo_label(url))


def policy_geo_urls(settings):
    urls = []
    for rule in (settings.get("egress") or {}).get("rules", []):
        if isinstance(rule, dict) and isinstance(rule.get("geoUrls"), list):
            urls.extend(url for url in rule["geoUrls"] if isinstance(url, str))
    return list(dict.fromkeys(urls))


# ---------- v2ray geosite.dat / geoip.dat sources ----------
# When a .dat URL is set for a kind, geosite:<name> / geoip:<name> categories are read
# from that file (for example Runet Freedom's ru-blocked) instead of MetaCubeX JSON.
GEO_KINDS = ("geosite", "geoip")
GEO_DAT_HOSTS = {"github.com", "raw.githubusercontent.com", "cdn.jsdelivr.net", "fastly.jsdelivr.net",
                 "testingcf.jsdelivr.net"}
# GitHub release downloads redirect to its asset storage.
GEO_DAT_REDIRECT_HOSTS = GEO_DAT_HOSTS | {"objects.githubusercontent.com", "release-assets.githubusercontent.com"}
GEO_DAT_MAX_BYTES = 128 * 1024 * 1024


def normalize_geo_sources(value):
    if not isinstance(value, dict) or set(value) - set(GEO_KINDS):
        raise ValueError("geo_sources must be an object with geosite and/or geoip URLs")
    sources = {}
    for kind in GEO_KINDS:
        url = value.get(kind, "")
        if not isinstance(url, str) or len(url) > 2048:
            raise ValueError(f"invalid {kind}.dat URL")
        url = url.strip()
        if not url:
            continue
        parsed = urllib.parse.urlsplit(url)
        if (parsed.scheme != "https" or parsed.hostname not in GEO_DAT_HOSTS or parsed.username
                or parsed.port or not parsed.path.lower().endswith(".dat")):
            raise ValueError(f"{kind}.dat must be an https link to a .dat file on GitHub or jsDelivr")
        sources[kind] = url
    return sources


class GeoDatRedirects(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        target = urllib.parse.urlsplit(newurl)
        if target.scheme != "https" or target.hostname not in GEO_DAT_REDIRECT_HOSTS:
            return None  # urllib then raises HTTPError for the redirect status
        return super().redirect_request(req, fp, code, msg, headers, newurl)


def geo_cache_dir():
    return DATA_DIR / "geo-cache"


GEO_DAT_LOCKS = {kind: threading.Lock() for kind in ("geosite", "geoip")}


def fetch_geo_dat(kind, url, force=False):
    """Return a cached .dat path for url, downloading it when missing, stale or forced."""
    with GEO_DAT_LOCKS.get(kind, threading.Lock()):  # one download per kind at a time
        return _fetch_geo_dat(kind, url, force)


def _fetch_geo_dat(kind, url, force):
    directory = geo_cache_dir()
    path, meta_path = directory / f"{kind}.dat", directory / f"{kind}.json"
    meta = load_json(meta_path, {})
    age = time.time() - float(meta.get("downloaded", 0) or 0)
    if not force and path.exists() and meta.get("url") == url and age < GEO_REFRESH_INTERVAL:
        return path
    directory.mkdir(parents=True, exist_ok=True)
    opener = urllib.request.build_opener(GeoDatRedirects())
    handle, temp_name = tempfile.mkstemp(prefix=f".{kind}.", suffix=".download", dir=directory)
    os.close(handle)
    temp = Path(temp_name)
    size = 0
    try:
        with opener.open(urllib.request.Request(url, headers={"User-Agent": "mita-geo"}), timeout=30) as response, \
                temp.open("wb") as out:
            while chunk := response.read(1024 * 1024):
                size += len(chunk)
                if size > GEO_DAT_MAX_BYTES:
                    raise ValueError(f"{kind}.dat exceeds {GEO_DAT_MAX_BYTES // (1024 * 1024)} MiB")
                out.write(chunk)
    except urllib.error.HTTPError as exc:
        temp.unlink(missing_ok=True)
        raise ValueError(f"could not download {kind}.dat: HTTP {exc.code}") from exc
    except (OSError, HTTPException) as exc:
        temp.unlink(missing_ok=True)
        raise ValueError(f"could not download {kind}.dat") from exc
    except ValueError:
        temp.unlink(missing_ok=True)
        raise
    if not size:
        temp.unlink(missing_ok=True)
        raise ValueError(f"{kind}.dat is empty")
    temp.replace(path)
    write_json(meta_path, {"url": url, "downloaded": time.time(), "downloaded_at": utc_now(), "bytes": size})
    return path


def geo_dat_status():
    status = {}
    for kind in GEO_KINDS:
        meta = load_json(geo_cache_dir() / f"{kind}.json", {})
        if meta.get("url"):
            status[kind] = {"url": meta["url"], "downloaded_at": meta.get("downloaded_at"), "bytes": meta.get("bytes")}
    return status


def _pb_varint(buf, pos):
    result = shift = 0
    while True:
        if pos >= len(buf) or shift > 63:
            raise ValueError("corrupt .dat file")
        byte = buf[pos]
        pos += 1
        result |= (byte & 0x7F) << shift
        if byte < 0x80:
            return result, pos
        shift += 7


def _pb_fields(buf, start, end):
    """Yield (field, wire_type, value) of one protobuf message; bytes fields as (start, end)."""
    pos = start
    while pos < end:
        key, pos = _pb_varint(buf, pos)
        field, wire = key >> 3, key & 7
        if wire == 0:
            value, pos = _pb_varint(buf, pos)
        elif wire == 2:
            length, pos = _pb_varint(buf, pos)
            value = (pos, pos + length)
            pos += length
        elif wire == 1:
            value, pos = None, pos + 8
        elif wire == 5:
            value, pos = None, pos + 4
        else:
            raise ValueError("corrupt .dat file")
        if pos > end:
            raise ValueError("corrupt .dat file")
        yield field, wire, value


def _pb_text(buf, span):
    return bytes(buf[span[0]:span[1]]).decode("utf-8", "replace")


def read_dat_category(path, kind, name):
    """Extract one category from a v2ray geosite.dat / geoip.dat (GeoSiteList / GeoIPList)."""
    name, _, attribute = name.partition("@")
    with path.open("rb") as handle:
        if os.fstat(handle.fileno()).st_size == 0:
            raise ValueError(f"{kind}.dat is empty")
        with mmap.mmap(handle.fileno(), 0, access=mmap.ACCESS_READ) as buf:
            for field, wire, entry in _pb_fields(buf, 0, len(buf)):
                if field != 1 or wire != 2:
                    continue
                code = next((_pb_text(buf, v) for f, w, v in _pb_fields(buf, *entry) if f == 1 and w == 2), "")
                if code.lower() != name:
                    continue
                if kind == "geosite":
                    return _dat_geosite(buf, entry, attribute)
                return _dat_geoip(buf, entry)
    raise ValueError(f"no category {name!r} in {kind}.dat")


def _dat_geosite(buf, entry, attribute):
    # Domain.Type: 0 keyword, 1 regex, 2 domain (suffix), 3 full (exact)
    keys = {0: "domain_keyword", 1: "domain_regex", 2: "domain_suffix", 3: "domain"}
    values = {key: [] for key in keys.values()}
    for field, wire, span in _pb_fields(buf, *entry):
        if field != 2 or wire != 2:
            continue
        kind, value, attributes = 2, "", set()
        kind_seen = False
        for f, w, v in _pb_fields(buf, *span):
            if f == 1 and w == 0:
                kind, kind_seen = v, True
            elif f == 2 and w == 2:
                value = _pb_text(buf, v)
            elif f == 3 and w == 2:
                attributes.update(_pb_text(buf, av) for af, aw, av in _pb_fields(buf, *v) if af == 1 and aw == 2)
        if not kind_seen:
            kind = 0  # protobuf default: Plain (keyword)
        if (attribute and attribute not in attributes) or kind not in keys or not value:
            continue
        values[keys[kind]].append(value.lower() if kind in (2, 3) else value)
    rule = {key: list(dict.fromkeys(items)) for key, items in values.items() if items}
    if not rule:
        raise ValueError("the category is empty")
    return {"version": 2, "rules": [rule]}


def _dat_geoip(buf, entry):
    ranges = []
    for field, wire, value in _pb_fields(buf, *entry):
        if field == 3 and wire == 0 and value:
            raise ValueError("reverse-match GeoIP categories are not supported")
        if field != 2 or wire != 2:
            continue
        address, prefix = b"", 0
        for f, w, v in _pb_fields(buf, *value):
            if f == 1 and w == 2:
                address = bytes(buf[v[0]:v[1]])
            elif f == 2 and w == 0:
                prefix = v
        try:
            network = ipaddress.ip_network((ipaddress.ip_address(address), prefix), strict=False)
        except ValueError:
            continue
        if network.prefixlen:
            ranges.append(str(network))
    if not ranges:
        raise ValueError("the category has no networks")
    return {"version": 2, "rules": [{"ip_cidr": list(dict.fromkeys(ranges))}]}


def geo_category(item):
    label = geo_label(item)
    return tuple(label.split(":", 1)) if label != item else None


def geo_snapshot_source(item, sources):
    """Where a policy list entry is read from: a .dat URL, or "json" (MetaCubeX / GitHub JSON)."""
    category = geo_category(item)
    return sources.get(category[0], "json") if category else "json"


def geo_rules_dir():
    return geo_cache_dir() / "rules"


GEO_RULE_FILE_RE = re.compile(r"[0-9a-f]{32}\.json")
GEO_RULE_PRUNE_AGE = 60 * 60  # keep fresh unreferenced files: a save may be about to use them


def write_geo_rule_set(rule_set):
    """Store a rule set under its content hash; existing files are never rewritten.

    A failed save or a rollback therefore always finds the files the previous
    settings point to unchanged.
    """
    payload = json.dumps(rule_set, sort_keys=True)
    digest = hashlib.sha256(payload.encode()).hexdigest()
    path = geo_rules_dir() / f"{digest[:32]}.json"
    if not path.exists():
        path.parent.mkdir(parents=True, exist_ok=True)
        write_json(path, rule_set)
    return path, digest


def geo_snapshot_path(snapshot):
    name = (snapshot or {}).get("file")
    if isinstance(name, str) and GEO_RULE_FILE_RE.fullmatch(name):
        path = geo_rules_dir() / name
        return path if path.exists() else None
    return None


def prune_geo_rule_sets(settings):
    directory = geo_rules_dir()
    if not directory.is_dir():
        return
    used = {snap.get("file") for snap in (settings.get("geo_snapshots") or {}).values()}
    now = time.time()
    for path in directory.glob("*.json"):
        try:
            if path.name not in used and now - path.stat().st_mtime > GEO_RULE_PRUNE_AGE:
                path.unlink()
        except OSError:
            pass


def download_geo_snapshot(item, sources=None):
    """Fetch one policy list entry, store it as a local sing-box rule set, return its metadata."""
    if sources is None:
        sources = get_settings().get("geo_sources") or {}
    source = geo_snapshot_source(item, sources)
    if source == "json":
        rule_set = fetch_geo_json(item)
    else:
        kind, name = geo_category(item)
        try:
            rule_set = read_dat_category(fetch_geo_dat(kind, source), kind, name)
        except ValueError as exc:
            raise ValueError(f"{kind}:{name}: {exc}") from exc
    path, digest = write_geo_rule_set(rule_set)
    return {"source": source, "updated_at": utc_now(), "sha256": digest, "file": path.name,
            **rule_set_counts(rule_set)}


def stale_geo_snapshots(items, snapshots, sources):
    """Policy list entries without a stored rule set, or with one taken from another source."""
    return [item for item in items
            if item not in snapshots or snapshots[item].get("source", "json") != geo_snapshot_source(item, sources)
            or geo_snapshot_path(snapshots[item]) is None]


def refresh_geo_sources():
    """Re-download every list used by a routing policy; keep old data on failure."""
    with LOCK:
        settings = get_settings()
        urls = policy_geo_urls(settings)
        sources = settings.get("geo_sources") or {}
    for kind, url in sources.items():
        if any(geo_snapshot_source(item, sources) == url for item in urls):
            try:
                fetch_geo_dat(kind, url, force=True)
            except ValueError as exc:
                print(f"[web] {kind}.dat update failed ({exc}); using the cached copy", flush=True)
    fresh = {}
    for url in urls:
        try:
            fresh[url] = download_geo_snapshot(url, sources)
        except ValueError:
            print(f"[web] Geo update failed for {geo_label(url)}; keeping the previous list", flush=True)
    with LOCK:
        settings = get_settings()
        used = set(policy_geo_urls(settings))
        snapshots = {url: snap for url, snap in settings.get("geo_snapshots", {}).items() if url in used}
        changed = len(snapshots) != len(settings.get("geo_snapshots", {}))
        current_sources = settings.get("geo_sources") or {}
        for url, snapshot in fresh.items():
            old = snapshots.get(url, {})
            if (url in used and snapshot["source"] == geo_snapshot_source(url, current_sources)
                    and (old.get("sha256"), old.get("source", "json")) != (snapshot["sha256"], snapshot["source"])):
                snapshots[url] = snapshot
                changed = True
        if changed:
            previous = copy.deepcopy(get_settings())
            settings["geo_snapshots"] = snapshots
            # Updated lists are new files; restart sing-box on them (rolls back on failure).
            apply_routing(settings, previous)
            prune_geo_rule_sets(settings)
            print("[web] Geo lists updated and applied", flush=True)


def geo_refresh_worker(stop_event=None):
    delay = 60  # first check soon after start, then daily
    while not (stop_event.wait(delay) if stop_event else time.sleep(delay)):
        delay = GEO_REFRESH_INTERVAL
        try:
            refresh_geo_sources()
        except (ValueError, OSError, StateError):
            print("[web] Geo update failed; keeping the previous lists", flush=True)


# ---------- sing-box routing ----------
# Mita sends all traffic to sing-box's "router" inbound; sing-box applies the routing
# policies (domains, CIDRs, GeoSite/GeoIP rule sets) and picks an outbound, direct or
# block. Each outbound also gets a "via" inbound, where every outbound target is
# replaced by that outbound (an account's outbound override), and a "probe" inbound
# that always uses it (health checks).
ROUTER_NAME = "router"
ROUTER_PORT = 1180
FINAL_TARGETS = ("direct", "block")


def egress_extra_proxy_names(settings):
    """Outbound names routing policies may use."""
    return tuple(entry["name"] for entry in outbound_entries(settings))


def routing_policies(settings):
    """Validated routing policies (stored as egress rules for compatibility)."""
    egress = settings.get("egress") or {}
    if egress.get("proxies"):
        raise ValueError("SOCKS5 proxies are added in the Outbounds tab now (socks5:// link)")
    rules = normalize_egress({"rules": egress.get("rules", [])},
                             extra_proxy_names=egress_extra_proxy_names(settings))["rules"]
    for rule in rules:
        label = f" {rule['name']!r}" if rule.get("name") else ""
        if "*" in rule["domainNames"] or "*" in rule["ipRanges"]:
            raise ValueError(f"policy{label}: use 'Everything else' instead of *")
        if rule["action"] == "PROXY" and len(rule["proxyNames"]) != 1:
            raise ValueError(f"policy{label} must use exactly one outbound")
    return rules


def normalize_routing_final(value, settings):
    if value is None or value == "":
        value = "direct"
    if not isinstance(value, str) or (value not in FINAL_TARGETS and value not in egress_extra_proxy_names(settings)):
        raise ValueError("'Everything else' must be direct, block or a saved outbound")
    return value


def routing_final(settings):
    value = settings.get("routing_final") or "direct"
    if value not in FINAL_TARGETS and value not in egress_extra_proxy_names(settings):
        raise ValueError(f"'Everything else' uses outbound {value!r}, which is not defined")
    return value


def routing_enabled(settings):
    return bool(
        outbound_entries(settings) or (settings.get("egress") or {}).get("rules")
        or (settings.get("routing_final") or "direct") != "direct")


def routing_active(settings):
    """Whether the Mita config built from these settings routes through sing-box."""
    return routing_enabled(settings) and sing_box_available()


APPLIED_ROUTER = False  # the running Mita sends its traffic to the sing-box router


def sing_box_needed(settings):
    """sing-box must run while the settings route through it *or* the running Mita still
    does; otherwise turning routing off would cut traffic until Mita restarts."""
    if os.environ.get("MITA_CONTROL_SOCKET"):
        load_applied_proxy_outbounds()
    return sing_box_available() and (routing_enabled(settings) or APPLIED_ROUTER)


def router_password(settings):
    if settings.get("router_password"):
        return settings["router_password"]
    # Fallback until initialize() stores a random one: derived from outbound secrets.
    seed = json.dumps(sorted(entry["password"] for entry in outbound_entries(settings)))
    return hashlib.sha256(b"mita-router:" + seed.encode()).hexdigest()[:32]


def ensure_router_password(settings):
    settings.setdefault("router_password", secrets.token_urlsafe(24))


def validate_postgres_outbound(settings):
    via = settings.get("postgres_outbound") or ""
    if not via or not (settings.get("postgres_dsn") or "").strip():
        return  # without a connection string the choice has no effect
    if via not in egress_extra_proxy_names(settings):
        raise ValueError(f"the PostgreSQL connection uses outbound {via!r}, which is not defined")
    pg_forward_target(settings.get("postgres_dsn") or "")


def managed_egress(settings):
    """The egress config Mita runs: everything goes to the sing-box router."""
    routing_policies(settings)
    routing_final(settings)
    validate_postgres_outbound(settings)
    proxies = [{"name": ROUTER_NAME, "protocol": "SOCKS5_PROXY_PROTOCOL", "host": "127.0.0.1", "port": ROUTER_PORT,
                "socks5Authentication": {"user": "mita", "password": router_password(settings)}}]
    return {"proxies": proxies, "rules": [
        {"domainNames": ["*"], "ipRanges": ["*"], "action": "PROXY", "proxyNames": [ROUTER_NAME]}]}


def loopback_socks(tag, port, password):
    return {"type": "socks", "tag": tag, "listen": "127.0.0.1", "listen_port": port,
            "users": [{"username": "mita", "password": password}]}


def sing_box_config(settings):
    entries = outbound_entries(settings)
    policies = routing_policies(settings)
    final = routing_final(settings)
    snapshots = settings.get("geo_snapshots", {})
    index = {entry["name"]: i for i, entry in enumerate(entries)}

    inbounds = [loopback_socks("router", ROUTER_PORT, router_password(settings))]
    outbounds, endpoints, rules, rule_sets = [], [], [], {}
    for i, entry in enumerate(entries):
        validate_sing_box_outbound(entry["outbound"])
        inbounds.append(loopback_socks(f"probe-{i}", entry["port"], entry["password"]))
        outbound = dict(entry["outbound"], tag=f"out-{i}")
        if outbound["type"] in OUTBOUND_ENDPOINT_TYPES:
            if outbound["type"] == "awg":
                outbound.setdefault("useIntegratedTun", False)
            endpoints.append(outbound)
        else:
            outbounds.append(outbound)
        rules.append({"inbound": [f"probe-{i}"], "outbound": f"out-{i}"})
    outbounds.append({"type": "direct", "tag": "direct"})
    via_db = settings.get("postgres_outbound") or ""
    if via_db and (settings.get("postgres_dsn") or "").strip():
        host, port = pg_forward_target(settings.get("postgres_dsn") or "")
        inbounds.append({"type": "direct", "tag": "postgres", "listen": "127.0.0.1", "listen_port": PG_FORWARD_PORT,
                         "network": "tcp", "override_address": host, "override_port": port})
        rules.append({"inbound": ["postgres"], "outbound": f"out-{index[via_db]}"})
    # Clients may connect by IP; sniffing recovers the host name for domain rules.
    rules.append({"inbound": ["router"], "action": "sniff"})

    def target(action, proxy):
        if action == "REJECT":
            return {"action": "reject"}
        if action == "DIRECT":
            return {"outbound": "direct"}
        return {"outbound": f"out-{index[proxy]}"}

    final_action = "REJECT" if final == "block" else "DIRECT" if final == "direct" else "PROXY"
    for inbound in ("router",):
        for policy in policies:
            action = target(policy["action"], (policy["proxyNames"] or [None])[0])
            match = {}
            if policy["domainNames"]:
                match["domain_suffix"] = policy["domainNames"]
            if policy["ipRanges"]:
                match["ip_cidr"] = policy["ipRanges"]
            if match:
                rules.append({"inbound": [inbound], **match, **action})
            tags = []
            for item in policy.get("geoUrls", []):
                path = geo_snapshot_path(snapshots.get(item))
                if path is not None:
                    tag = "geo-" + path.stem
                    rule_sets[tag] = {"type": "local", "tag": tag, "format": "source", "path": str(path)}
                    tags.append(tag)
            if tags:
                rules.append({"inbound": [inbound], "rule_set": tags, **action})
        rules.append({"inbound": [inbound], **target(final_action, final)})
    config = {"log": {"level": "warn"}, "inbounds": inbounds, "outbounds": outbounds,
              "route": {"rules": rules, "final": "direct"}}
    if endpoints:
        config["endpoints"] = endpoints
    if rule_sets:
        config["route"]["rule_set"] = list(rule_sets.values())
    return config


def sing_box_config_or_none(settings):
    if not sing_box_needed(settings):
        return None
    try:
        return sing_box_config(settings)
    except (ValueError, KeyError):
        return None


def apply_routing(updated, previous, persist=None):
    """Bring sing-box in line with updated settings, then persist; roll back on failure."""
    ensure_router_password(updated)
    config = sing_box_config(updated) if sing_box_needed(updated) else None
    SING_BOX.replace(config, sing_box_config_or_none(previous),
                     persist or (lambda: write_json(SETTINGS_PATH, updated)))


# Track the router mode the running Mita started with. Switching between direct
# and sing-box routing requires a Mita restart; changes within sing-box do not.
def applied_outbounds_path():
    # Keep the existing marker filename so upgrades retain the running router state.
    return DATA_DIR / "mita-applied-outbounds.json"


APPLIED_EGRESS = None  # fingerprint of the egress config the running Mita uses


def egress_fingerprint(settings):
    try:
        egress = build_mita_config([], settings).get("egress", {})
    except (ValueError, StateError):
        return None
    return hashlib.sha256(json.dumps(egress, sort_keys=True).encode()).hexdigest()


def record_applied_proxy_outbounds(persist=False):
    global APPLIED_EGRESS, APPLIED_ROUTER
    settings = get_settings()
    APPLIED_EGRESS = egress_fingerprint(settings)
    APPLIED_ROUTER = routing_active(settings)
    if persist:
        write_json(applied_outbounds_path(), {"egress": APPLIED_EGRESS, "router": APPLIED_ROUTER})


def load_applied_proxy_outbounds():
    """Read what `--init` or the last restart recorded for the running Mita; unknown means nothing is live."""
    global APPLIED_EGRESS, APPLIED_ROUTER
    value = load_json(applied_outbounds_path(), None)
    if isinstance(value, dict):
        APPLIED_EGRESS = value.get("egress") if isinstance(value.get("egress"), str) else None
        APPLIED_ROUTER = value.get("router") is True
    else:
        APPLIED_EGRESS, APPLIED_ROUTER = None, False


def restart_pending(settings):
    """Only turning the Mita-to-sing-box bridge on/off requires a restart."""
    if os.environ.get("MITA_CONTROL_SOCKET"):
        load_applied_proxy_outbounds()
    return APPLIED_EGRESS is not None and routing_active(settings) != APPLIED_ROUTER


def restart_mita():
    """Apply the saved Mita config without restarting the backend or outbound router."""
    with LOCK:
        rebuild_mita_config()
        control_socket = os.environ.get("MITA_CONTROL_SOCKET")
        if control_socket:
            try:
                with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as conn:
                    conn.settimeout(30)
                    conn.connect(control_socket)
                    conn.sendall(b"restart\n")
                    reply = b""
                    while not reply.endswith(b"\n") and len(reply) < 8192:
                        block = conn.recv(8192 - len(reply))
                        if not block:
                            break
                        reply += block
                answer = json.loads(reply)
            except (OSError, ValueError) as exc:
                raise MitaReloadError(f"Mita control service unavailable: {exc}") from exc
            if not answer.get("ok"):
                raise MitaReloadError("Mita restart failed: " + str(answer.get("error", "unknown error")))
            output = ["Mita restarted in its own container"]
        else:
            # Local development and old single-container installations.
            output = []
            for command in ("stop", "start"):
                for attempt in range(2):
                    proc = subprocess.run(["/usr/bin/mita", command], stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                                          text=True, timeout=30, env=os.environ.copy())
                    if proc.returncode == 0:
                        break
                    time.sleep(1)
                output.append(proc.stdout.strip())
                if proc.returncode:
                    raise MitaReloadError(f"mita {command} failed: {proc.stdout.strip()}")
        record_applied_proxy_outbounds(persist=True)
        if not sing_box_needed(get_settings()):
            SING_BOX.stop()  # Mita no longer routes through it
    return "\n".join(filter(None, output))


class SingBoxBridge:
    """Run one sing-box process with a loopback SOCKS5 inbound per outbound."""

    def __init__(self):
        self.process = None

    def running(self):
        return self.process is not None and self.process.poll() is None

    @staticmethod
    def stop_process(process):
        if process is not None and process.poll() is None:
            process.terminate()
            try:
                process.wait(timeout=3)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()

    def stop(self):
        self.stop_process(self.process)
        self.process = None

    @staticmethod
    def check(config):
        try:
            result = subprocess.run(
                [str(SING_BOX_BINARY), "check", "-c", "/dev/stdin"],
                input=json.dumps(config), text=True, capture_output=True, timeout=10,
            )
        except (OSError, subprocess.TimeoutExpired) as exc:
            raise ValueError("could not validate the awgm-box configuration") from exc
        if result.returncode:
            detail = (result.stderr or result.stdout).strip().splitlines()
            raise ValueError("awgm-box rejected the configuration" + (f": {detail[-1][:300]}" if detail else ""))

    def start(self, config):
        ports = [inbound["listen_port"] for inbound in config["inbounds"]]
        for port in ports:
            try:
                with socket.socket() as probe:
                    probe.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
                    probe.bind(("127.0.0.1", port))
            except OSError as exc:
                raise ValueError(f"awgm-box needs loopback port {port} to be free") from exc

        with tempfile.TemporaryDirectory(prefix="mita-awgm-box-") as directory:
            path = Path(directory) / "config.json"
            write_json(path, config)
            process = subprocess.Popen(
                [str(SING_BOX_BINARY), "run", "-c", str(path)],
                stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
            )
            try:
                pending = set(ports)
                for _ in range(50):
                    if process.poll() is not None:
                        break
                    for port in list(pending):
                        try:
                            with socket.create_connection(("127.0.0.1", port), timeout=0.1):
                                pending.discard(port)
                        except OSError:
                            pass
                    if not pending and process.poll() is None:
                        self.process = process
                        return
                    time.sleep(0.1)
            finally:
                if self.process is not process:
                    self.stop_process(process)
        raise ValueError("awgm-box could not start its local SOCKS5 listeners")

    def replace(self, updated, previous, persist):
        """Switch to the updated config (None stops sing-box), or roll back to the previous one."""
        if updated:
            self.check(updated)
        self.stop()
        try:
            if updated:
                self.start(updated)
            persist()
        except (ValueError, OSError) as original:
            self.stop()
            if previous:
                try:
                    self.start(previous)
                except (ValueError, OSError) as rollback:
                    raise ValueError(f"{original}; previous awgm-box also failed to restart: {rollback}") from original
            raise


SING_BOX = SingBoxBridge()


def supervise_sing_box(stop_event):
    delay = 1
    while not stop_event.wait(delay):
        with LOCK:
            if stop_event.is_set():
                return
            try:
                config = sing_box_config_or_none(get_settings())
                if config and not SING_BOX.running():
                    SING_BOX.start(config)
                    print("[web] awgm-box restarted", flush=True)
                delay = 1
            except (ValueError, OSError, StateError):
                delay = min(delay * 2, 60)
                print(f"[web] awgm-box unavailable; retrying in {delay}s", flush=True)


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
    result = {"ok": False, "latency_ms": None, "error": "", "checked_at": utc_now()}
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
    with LOCK:
        entry = next((e for e in outbound_entries(get_settings()) if e["name"] == name), None)
    if entry is None:
        return None
    result = probe_outbound_with_fallback(entry)
    OUTBOUND_HEALTH[name] = result
    return result


PREVIEW_PROBE_LOCK = threading.Lock()


def probe_unsaved_outbound(outbound):
    validate_subscription_outbound(outbound)
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        port = listener.getsockname()[1]
    entry = {"port": port, "password": secrets.token_urlsafe(24)}
    candidate = dict(outbound, tag="candidate")
    kind = "endpoints" if candidate["type"] in OUTBOUND_ENDPOINT_TYPES else "outbounds"
    config = {"inbounds": [loopback_socks("probe", port, entry["password"])],
              kind: [candidate], "route": {"final": "candidate"}}
    runner = SingBoxBridge()
    try:
        runner.check(config)
        runner.start(config)
        return probe_outbound_with_fallback(entry)
    finally:
        runner.stop()


def check_all_outbounds():
    with LOCK:
        names = [entry["name"] for entry in outbound_entries(get_settings())]
    for stale in set(OUTBOUND_HEALTH) - set(names):
        OUTBOUND_HEALTH.pop(stale, None)
    results = {}
    for name in names:
        result = check_outbound(name)
        if result is not None:
            results[name] = result
    return results


def notification_settings():
    settings = load_json(NOTIFICATIONS_PATH, {}, strict=True)
    if not isinstance(settings, dict):
        raise StateError("notifications.json has an invalid structure")
    return settings


TELEGRAM_MAX_CHATS = 32
TELEGRAM_CHAT_ID_RE = re.compile(r"(?:-?[1-9][0-9]{0,19}|@[A-Za-z0-9_]{1,32})")


def normalize_telegram_chat_ids(value):
    """Accept old single-ID settings and new JSON arrays without duplicate recipients."""
    if isinstance(value, str):
        value = value.replace("\n", ",").split(",")
    if not isinstance(value, list) or len(value) > TELEGRAM_MAX_CHATS:
        raise ValueError(f"chat_ids must be an array of at most {TELEGRAM_MAX_CHATS} chat IDs")
    ids = []
    for item in value:
        if not isinstance(item, str):
            raise ValueError("Telegram chat IDs must be strings")
        item = item.strip()
        if item and not TELEGRAM_CHAT_ID_RE.fullmatch(item):
            raise ValueError(f"invalid Telegram chat ID: {item[:64]}")
        if item and item not in ids:
            ids.append(item)
    return ids


def telegram_settings(settings=None):
    if settings is None:
        settings = notification_settings()
    env_ids = os.environ.get("MITA_TELEGRAM_CHAT_IDS", "") or os.environ.get("MITA_TELEGRAM_CHAT_ID", "")
    return {
        "enabled": settings.get("enabled", os.environ.get("MITA_TELEGRAM_ENABLED", "").lower() == "true"),
        "bot_token": settings.get("bot_token", os.environ.get("MITA_TELEGRAM_BOT_TOKEN", "").strip()),
        "chat_ids": normalize_telegram_chat_ids(settings.get("chat_ids", settings.get("chat_id", env_ids))),
        "outbound": settings.get("outbound", ""),
    }


def public_telegram_settings(settings):
    return {"enabled": settings["enabled"], "chat_ids": settings["chat_ids"], "outbound": settings["outbound"],
            "has_bot_token": bool(settings["bot_token"])}


def validate_telegram_settings(settings, require_credentials=False):
    token, chat_ids = settings["bot_token"], settings["chat_ids"]
    if not isinstance(token, str) or (token and not re.fullmatch(r"[0-9]{1,20}:[A-Za-z0-9_-]{1,128}", token)):
        raise ValueError("invalid Telegram bot token")
    if normalize_telegram_chat_ids(chat_ids) != chat_ids:
        raise ValueError("chat_ids must contain unique, non-empty Telegram chat IDs")
    if (settings["enabled"] or require_credentials) and (not token or not chat_ids):
        raise ValueError("a Telegram bot token and at least one chat ID are required")


class OutboundHTTPSConnection(HTTPSConnection):
    def __init__(self, host, entry, timeout):
        super().__init__(host, timeout=timeout)
        self.entry = entry

    def connect(self):
        raw = connect_outbound(self.entry, self.host, self.port, self.timeout)
        try:
            self.sock = self._context.wrap_socket(raw, server_hostname=self.host)
        except Exception:
            raw.close()
            raise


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


def send_telegram_message(settings, message):
    validate_telegram_settings(settings, require_credentials=True)
    via = settings.get("outbound")
    if via:
        entry = next((e for e in outbound_entries(get_settings()) if e["name"] == via), None)
        if entry is None:
            raise OSError("The Telegram outbound no longer exists. Select another in Notifications.")
    failures = []
    for chat_id in settings["chat_ids"]:
        conn = OutboundHTTPSConnection("api.telegram.org", entry, timeout=10) if via \
            else HTTPSConnection("api.telegram.org", timeout=5)
        try:
            payload = {"chat_id": chat_id, "text": message}
            if settings.get("_parse_mode") == "MarkdownV2":
                payload["parse_mode"] = "MarkdownV2"
            conn.request("POST", f"/bot{settings['bot_token']}/sendMessage",
                         json.dumps(payload), {"Content-Type": "application/json"})
            response = conn.getresponse()
            payload = json.loads(response.read(65536)) if response.status == 200 else None
            if response.status != 200 or not isinstance(payload, dict) or payload.get("ok") is not True:
                failures.append(chat_id)
        except (OSError, HTTPException, ValueError):
            # Avoid logging transport exceptions that could include the request path and token.
            failures.append(chat_id)
        finally:
            conn.close()
    if failures:
        route = f"via outbound {via}" if via else "via the direct connection"
        raise OSError(f"Telegram delivery failed {route} for {', '.join(failures)}. "
                      "Check connectivity, bot permissions and chat IDs.")


SMTP_DEFAULTS = {
    "enabled": False, "host": "", "port": 587, "security": "starttls",
    "username": "", "password": "", "sender": "", "recipient": "",
}


def smtp_settings(settings=None):
    if settings is None:
        settings = notification_settings()
    saved = settings.get("smtp", {})
    if not isinstance(saved, dict):
        raise StateError("notifications.json has invalid SMTP settings")
    return {key: saved.get(key, default) for key, default in SMTP_DEFAULTS.items()}


def public_smtp_settings(settings):
    return {**{key: value for key, value in settings.items() if key != "password"},
            "has_password": bool(settings["password"])}


def validate_smtp_settings(settings, require_server=False):
    host = settings["host"]
    if host and not re.fullmatch(r"[A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?", host):
        try:
            ipaddress.IPv6Address(host)
        except ValueError:
            raise ValueError("enter an SMTP hostname or IP address") from None
    if settings["security"] not in ("starttls", "tls"):
        raise ValueError("SMTP security must be STARTTLS or TLS")
    for field in ("sender", "recipient"):
        value = settings[field]
        if value:
            try:
                address = Address(addr_spec=value)
                if not address.username or not address.domain:
                    raise ValueError
            except (ValueError, MessageError):
                raise ValueError(f"enter a single valid email address for {field}") from None
    if settings["enabled"] or require_server:
        if not (host and settings["sender"] and settings["recipient"]):
            raise ValueError("SMTP host, sender and recipient are required")
        if bool(settings["username"]) != bool(settings["password"]):
            raise ValueError("SMTP authentication requires both username and password")


def send_smtp_message(settings, message):
    validate_smtp_settings(settings, require_server=True)
    email = EmailMessage()
    email["Subject"] = message
    email["From"] = settings["sender"]
    email["To"] = settings["recipient"]
    email.set_content(message)
    context = ssl.create_default_context()
    host, port = settings["host"], settings["port"]
    client = None
    try:
        if settings["security"] == "tls":
            client = smtplib.SMTP_SSL(host, port, timeout=5, context=context)
        else:
            client = smtplib.SMTP(host, port, timeout=5)
            client.starttls(context=context)
        if settings["username"]:
            client.login(settings["username"], settings["password"])
        client.send_message(email)
    except smtplib.SMTPAuthenticationError:
        raise OSError("SMTP authentication failed. Check the username and password.") from None
    except (OSError, UnicodeError, ValueError):
        raise OSError("SMTP delivery failed. Check the server, port, TLS mode and email addresses.") from None
    finally:
        if client is not None:
            with contextlib.suppress(OSError):
                client.close()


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
    entry = next((item for item in outbound_entries(get_settings()) if item["name"] == name), None)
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
        ("Telegram", telegram_settings, OutboundAlertChannel(send_telegram_message)),
        ("SMTP", smtp_settings, OutboundAlertChannel(send_smtp_message)),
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
        except (StateError, ValueError, OSError) as exc:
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
            except (StateError, ValueError, OSError):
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
            except (StateError, ValueError, OSError):
                print(f"[web] {name} outbound notification failed; retrying on the next health check", flush=True)


def public_outbound(entry):
    public = {"name": entry["name"], "outbound": entry["outbound"], "port": entry["port"]}
    if entry.get("subscription"):
        binding = entry["subscription"]
        public["subscription"] = {key: binding.get(key) for key in ("checked_at", "error")}
        public["subscription"]["refresh"] = binding.get("refresh", True)
        if binding.get("server_name"):
            public["subscription"]["server_name"] = binding["server_name"]
    return public


def admin_settings(settings):
    settings = settings.copy()
    settings.pop("router_password", None)
    settings.pop("hysteria2_auth_secret", None)
    settings.pop("hysteria2_stats_secret", None)
    settings["postgres_outbound"] = settings.get("postgres_outbound") or ""
    settings["outbounds"] = [public_outbound(entry) for entry in outbound_entries(settings)]
    settings["routing_final"] = settings.get("routing_final") or "direct"

    def count(value):
        return len(value) if isinstance(value, list) else int(value or 0)
    settings["geo_snapshots"] = {
        url: {"domains": count(snap.get("domains")), "ip_ranges": count(snap.get("ip_ranges")),
              "updated_at": snap.get("updated_at"), "source": snap.get("source", "json")}
        for url, snap in settings.get("geo_snapshots", {}).items()
    }
    return settings


def migrate_to_router(settings):
    """Move earlier Mita-side routing data into the sing-box router model."""
    changed = False
    egress = settings.get("egress")
    if isinstance(egress, dict):
        entries = settings.setdefault("outbounds", [])
        names = {entry["name"] for entry in entries}
        for proxy in egress.get("proxies") or []:  # plain SOCKS5 proxies become sing-box outbounds
            name = proxy.get("name")
            if not isinstance(name, str) or name in names:
                continue
            outbound = {"type": "socks", "version": "5", "server": proxy.get("host"), "server_port": proxy.get("port")}
            auth = proxy.get("socks5Authentication") or {}
            if auth.get("user"):
                outbound.update(username=auth["user"], password=auth.get("password", ""))
            entries.append({"name": name, "outbound": outbound, "port": allocate_outbound_port(entries),
                            "password": secrets.token_urlsafe(24)})
            names.add(name)
        if egress.get("proxies"):
            egress["proxies"] = []
            changed = True
        kept = []
        for rule in egress.get("rules") or []:
            if not isinstance(rule, dict):
                continue
            rule = dict(rule)
            if len(rule.get("proxyNames") or []) > 1:
                rule["proxyNames"] = rule["proxyNames"][:1]
                changed = True
            wildcard = "*" in (rule.get("domainNames") or []) or "*" in (rule.get("ipRanges") or [])
            if wildcard:
                changed = True
                rule["domainNames"] = [d for d in rule.get("domainNames") or [] if d != "*"]
                rule["ipRanges"] = [r for r in rule.get("ipRanges") or [] if r != "*"]
                if not (rule["domainNames"] or rule["ipRanges"] or rule.get("geoUrls")):
                    # A catch-all policy becomes "Everything else".
                    if not settings.get("routing_final"):
                        action = rule.get("action")
                        settings["routing_final"] = "block" if action == "REJECT" else \
                            (rule.get("proxyNames") or ["direct"])[0] if action == "PROXY" else "direct"
                    continue
            kept.append(rule)
        egress["rules"] = kept
    for item, snap in list((settings.get("geo_snapshots") or {}).items()):
        if isinstance(snap.get("domains"), list) or isinstance(snap.get("ip_ranges"), list):
            rule = {}
            if snap.get("domains"):
                rule["domain_suffix"] = snap["domains"]
            if snap.get("ip_ranges"):
                rule["ip_cidr"] = snap["ip_ranges"]
            if rule:
                rule_set = {"version": 2, "rules": [rule]}
                path, digest = write_geo_rule_set(rule_set)
                settings["geo_snapshots"][item] = {
                    "source": snap.get("source", "json"), "updated_at": snap.get("updated_at"),
                    "sha256": digest, "file": path.name, **rule_set_counts(rule_set)}
            else:
                settings["geo_snapshots"].pop(item)
            changed = True
    if "router_password" not in settings:
        ensure_router_password(settings)
        changed = True
    return changed


def migrate_legacy_sing_box(settings):
    """Turn the old single built-in sing-box into an outbound plus a routing policy."""
    old = settings.pop("sing_box", None)
    if not old:
        return False
    entries = settings.setdefault("outbounds", [])
    if isinstance(old.get("outbound"), dict) and not any(e["name"] == LEGACY_SING_BOX_NAME for e in entries):
        port = SING_BOX_FIRST_PORT if all(e["port"] != SING_BOX_FIRST_PORT for e in entries) else allocate_outbound_port(entries)
        entries.append({"name": LEGACY_SING_BOX_NAME, "outbound": old["outbound"], "port": port,
                        "password": old.get("password") or secrets.token_urlsafe(24)})
    domains, ranges, urls = old.get("domains", []), old.get("ip_ranges", []), old.get("geo_urls", [])
    if domains or ranges or urls:
        egress = settings.setdefault("egress", {})
        egress.setdefault("proxies", [])
        rules = egress.setdefault("rules", [])
        limit = EGRESS_RULE_DESTINATION_LIMIT
        chunks = max(1, -(-max(len(domains), len(ranges)) // limit))
        for index in reversed(range(chunks)):
            rule = {"name": "sing-box" if index == 0 else f"sing-box ({index + 1})",
                    "domainNames": domains[index * limit:(index + 1) * limit],
                    "ipRanges": ranges[index * limit:(index + 1) * limit],
                    "action": "PROXY", "proxyNames": [LEGACY_SING_BOX_NAME]}
            if index == 0 and urls:
                rule["geoUrls"] = urls
            rules.insert(0, rule)
        snapshot = old.get("geo_snapshot")
        if urls and snapshot:
            settings.setdefault("geo_snapshots", {})[urls[0]] = {
                "domains": snapshot.get("domains", []), "ip_ranges": snapshot.get("ip_ranges", []),
                "skipped": snapshot.get("skipped", []), "updated_at": old.get("geo_updated_at"),
            }
    return True


def build_mita_config(users, settings):
    """Construct the Mita config without filesystem or subprocess side effects."""
    dns_policy = "PREFER_IPv4" if settings.get("prefer_ipv4", True) else "USE_FIRST_IP"
    mita_users = []
    for user in users:
        access = {
            "allowPrivateIP": bool(user.get("allow_private_ip", False)),
            # The admin panel and sing-box listen on the host's loopback (host networking).
            "allowLoopbackIP": False,
        }
        if user.get("legacy_enabled", True):
            mita_users.append({
                "name": user["username"],
                "password": user["password"],
                **access,
            })
        for device in user.get("devices", []):
            mita_users.append({
                "name": device["mita_username"],
                "password": device["password"],
                **access,
            })

    config = {
        "portBindings": [{"port": port, "protocol": "TCP"} for port in mieru_listen_ports()],
        "users": mita_users,
        "loggingLevel": settings.get("log_level", "INFO"),
        "dns": {"dualStack": dns_policy},
    }
    if routing_active(settings):
        config["egress"] = managed_egress(settings)
    return config


def rebuild_mita_config():
    with LOCK:
        config = build_mita_config(get_users(), get_settings())
        write_json(MITA_CONFIG_PATH, config)


def reload_mita():
    try:
        rebuild_mita_config()
        proc = subprocess.run(
            ["/usr/bin/mita", "reload"],
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
            timeout=10,
            env=os.environ.copy(),
        )
        return proc.returncode == 0, proc.stdout.strip()
    except Exception as exc:
        return False, str(exc)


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


def hy2_traffic_state():
    """Load historical hourly totals and the last durable Hysteria counters.

    Old installations stored the hourly buckets directly at the top level.
    """
    state = load_json(HY2_TRAFFIC_PATH, {})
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
            **{field: format_iec_bytes(value) for field, value in zip(TRAFFIC_FIELDS, sum(sums, []))},
            "last_active": last,
        }
    return result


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

    hy2_hours = hy2_traffic_state()["hours"]
    for account in accounts:
        for start, width, down, up in get_mita_traffic_history(account):
            add(start, width, down, up)
        for hour, down, up in hy2_hourly_buckets(hy2_hours.get(account), now_ms // HOUR_MS):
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
    hy2_rows = hy2_traffic_rows()
    result = []

    for user in get_users():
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
                    "name": device_display_name(device),
                    "kind": "device",
                    "device_id": device.get("id", ""),
                    **merge_protocol_traffic(row, hy2_rows.get(device.get("mita_username"))),
                })
            else:
                empty = {
                    "name": device_display_name(device),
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


def yaml_q(value):
    return json.dumps(str(value), ensure_ascii=False)


def device_display_name(device):
    model = str(device.get("model", "")).strip()
    os_name = str(device.get("os", "")).strip()
    os_version = str(device.get("os_version", "")).strip()
    if model:
        return model
    if os_name and os_version:
        return f"{os_name} {os_version}"
    if os_name:
        return os_name
    return "Device " + str(device.get("id", ""))[:6]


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
    with LOCK:
        for user in get_users():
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

    if routing_enabled(settings):
        outbounds = [{"name": "router", "type": "socks5", "socks5": {
            "addr": f"127.0.0.1:{ROUTER_PORT}", "username": "mita",
            "password": router_password(settings),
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
    settings = get_settings()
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
    if not get_settings().get("hysteria2_enabled"):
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
    with LOCK:
        settings = get_settings()
        accounts = hy2_accounts(get_users())
        if settings.get("hysteria2_enabled"):
            config = hysteria2_config(settings, get_users())
            encoded = json.dumps(config, indent=2, ensure_ascii=False) + "\n"  # JSON is valid YAML.
            exists = HY2_CONFIG_PATH.exists()
            if not exists or HY2_CONFIG_PATH.read_text() != encoded:
                # The watcher restarts Hysteria on config changes. Save the
                # counters before the old process disappears, if it is running.
                if exists:
                    try:
                        poll_hysteria2_traffic()
                    except (ValueError, OSError, StateError, urllib.error.URLError):
                        pass  # The optional Hysteria container may be stopped.
                write_json(HY2_CONFIG_PATH, config)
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
        except (ValueError, OSError, StateError, urllib.error.URLError) as exc:
            print(f"[web] Hysteria 2 sync failed: {type(exc).__name__}", flush=True)


def poll_hysteria2_traffic():
    """Checkpoint cumulative counters without resetting server-side statistics.

    Persisting the last sample together with hourly deltas avoids losing bytes
    when a disk write or the backend fails after fetching a sample.
    """
    with LOCK:
        if not get_settings().get("hysteria2_enabled"):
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
        write_json(HY2_TRAFFIC_PATH, state)


def hysteria2_traffic_worker(stop_event):
    while not stop_event.wait(60):
        try:
            poll_hysteria2_traffic()
        except (ValueError, OSError, StateError, urllib.error.URLError) as exc:
            print(f"[web] Hysteria 2 traffic collection failed: {type(exc).__name__}", flush=True)


def subscription_yaml(user, credential=None):
    settings = get_settings()
    credential = credential or {
        "username": user["username"],
        "password": user["password"],
        "label": user["username"],
    }
    name = "Mieru " + user["username"]
    label = str(credential.get("label", "")).strip()
    if label and label != user["username"]:
        name += " · " + label
    host = settings["public_mieru_host"]
    port = int(settings["public_mieru_port"])
    username = credential["username"]
    password = credential["password"]
    base = f"""mixed-port: 7890
allow-lan: false
mode: global
log-level: info
ipv6: true

proxies:
  - name: {yaml_q(name)}
    type: mieru
    server: {yaml_q(host)}
    port: {port}
    transport: TCP
    udp: true
    username: {yaml_q(username)}
    password: {yaml_q(password)}
    multiplexing: MULTIPLEXING_HIGH
"""
    if settings.get("hysteria2_enabled"):
        hy_host = settings.get("hysteria2_host") or host
        hy_sni = settings.get("hysteria2_sni") or hy_host
        hy_name = "Hysteria 2 " + user["username"]
        if label and label != user["username"]:
            hy_name += " · " + label
        base += f"""  - name: {yaml_q(hy_name)}
    type: hysteria2
    server: {yaml_q(hy_host)}
    port: {int(settings.get('hysteria2_port', 443))}
    password: {yaml_q(hy2_credential(username, password))}
    sni: {yaml_q(hy_sni)}
    skip-cert-verify: false
    udp: true
"""
    else:
        hy_name = None

    base += f"""
proxy-groups:
  - name: PROXY
    type: select
    proxies:
      - {yaml_q(name)}
"""
    if hy_name:
        base += f"      - {yaml_q(hy_name)}\n"
    return base


def find_user_by_token(token):
    return next(
        (
            user
            for user in get_users()
            if secrets.compare_digest(str(user.get("token", "")), token)
        ),
        None,
    )


def detect_platform_from_user_agent(user_agent):
    ua = str(user_agent or "").lower()
    if "android" in ua:
        return "android"
    # iOS browsers may request a desktop site and report Macintosh/Mac OS X.
    # Firefox (FxiOS) and other iOS-specific tokens must win over the Mac hint.
    if (
        any(token in ua for token in ("iphone", "ipad", "ipod", "fxios/", "crios/", "edgios/", "opios/"))
        or ("macintosh" in ua and "mobile/" in ua)
    ):
        return "ios"
    if "windows" in ua:
        return "windows"
    if "macintosh" in ua or "mac os x" in ua:
        return "macos"
    if "linux" in ua:
        return "linux"
    return "unknown"


def render_subscription_page(user, request_headers=None):
    template = SUBSCRIPTION_PAGE_PATH.read_text(encoding="utf-8")
    subscription_url = public_user(user)["subscription_url"]
    try:
        contact_email = normalize_contact_email(get_settings().get("contact_email", ""))
    except ValueError:
        contact_email = ""
    user_agent = ""
    if request_headers is not None:
        user_agent = str(request_headers.get("User-Agent", "") or "")
    bootstrap = json.dumps(
        {
            "username": user["username"],
            "url": subscription_url,
            "platform": detect_platform_from_user_agent(user_agent),
            # Without legacy access the subscription is only served to clients sending x-hwid.
            "hwid_required": not user.get("legacy_enabled", True),
            "clients": public_client_catalog(),
            "contact_email": contact_email,
        },
        ensure_ascii=False,
    ).replace("</", "<\\/")

    return (
        template
        .replace("@@PAGE_TITLE@@", html.escape("Mieru · " + user["username"]))
        .replace("@@BOOTSTRAP_JSON@@", bootstrap)
        .replace("@@SUBSCRIPTION_MODULE_URL@@", html.escape(
            "/sub/" + user["token"] + "/assets/subscription.mjs", quote=True
        ))
    )


def subscription_page_headers(page):
    """CSP pinned to the page's own inline scripts (the bootstrap differs per user)."""
    hashes = " ".join(
        "'sha256-" + base64.b64encode(hashlib.sha256(script.encode("utf-8")).digest()).decode("ascii") + "'"
        for script in re.findall(r"<script>(.*?)</script>", page, re.S)
    )
    return {
        "Content-Security-Policy": (
            f"default-src 'none'; script-src 'self' {hashes}; "
            "style-src 'unsafe-inline' https://fonts.googleapis.com; font-src https://fonts.gstatic.com; "
            "img-src data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
        ),
        "X-Content-Type-Options": "nosniff",
        "Referrer-Policy": "no-referrer",
        "X-Frame-Options": "DENY",
    }


def client_ip_from_endpoint(value):
    """Extract the peer IP from a server-observed IPv4 or bracketed IPv6 endpoint."""
    if not isinstance(value, str) or len(value) > 128:
        return None
    host, sep, port = value.rpartition(":")
    if not sep or not port.isascii() or not port.isdecimal() or not 1 <= int(port) <= 65535:
        return None
    if host.startswith("[") and host.endswith("]"):
        host = host[1:-1]
    elif ":" in host:
        return None
    if "%" in host:
        return None
    try:
        addr = ipaddress.ip_address(host)
    except ValueError:
        return None
    return str(getattr(addr, "ipv4_mapped", None) or addr)


def get_mita_client_ips():
    """Only authenticated, established Mieru sessions; never guess from shared IPs."""
    try:
        proc = subprocess.run(
            ["/usr/bin/mita", "get", "connections", "json"],
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, timeout=3,
        )
        if proc.returncode:
            return {}
        rows = json.loads(proc.stdout)
    except (OSError, subprocess.SubprocessError, ValueError, TypeError):
        return {}
    if not isinstance(rows, dict):
        return {}
    return {
        name: sorted({ip for endpoint in endpoints if (ip := client_ip_from_endpoint(endpoint))})
        for name, endpoints in rows.items()
        if isinstance(name, str) and isinstance(endpoints, list)
    }


# Only the latest successful Hysteria authentication address, in memory.
# QUIC can migrate without authenticating again, so this is not a live peer list.
HY2_CLIENT_IPS = {}
HY2_CLIENT_IPS_LOCK = threading.Lock()


def remember_hy2_client_ip(account, endpoint):
    ip = client_ip_from_endpoint(endpoint)
    if not account or not ip:
        return
    with HY2_CLIENT_IPS_LOCK:
        HY2_CLIENT_IPS.pop(account, None)
        HY2_CLIENT_IPS[account] = ip
        if len(HY2_CLIENT_IPS) > 4096:
            HY2_CLIENT_IPS.pop(next(iter(HY2_CLIENT_IPS)))


def admin_client_ips(users, settings):
    mita_ips = get_mita_client_ips()
    active = {d.get("mita_username") for u in users for d in u.get("devices", [])}
    with HY2_CLIENT_IPS_LOCK:
        for name in list(HY2_CLIENT_IPS):
            if name not in active or not settings.get("hysteria2_enabled"):
                HY2_CLIENT_IPS.pop(name, None)
        return {
            name: {"mita_ips": mita_ips.get(name, []), "hy2_last_ip": HY2_CLIENT_IPS.get(name)}
            for name in active if name
        }


def public_device(device, client_ips=None):
    return {
        "id": device.get("id", ""),
        "hwid": device.get("hwid", ""),
        "name": device_display_name(device),
        "os": device.get("os", ""),
        "os_version": device.get("os_version", ""),
        "model": device.get("model", ""),
        "user_agent": device.get("user_agent", ""),
        "first_seen": device.get("first_seen", ""),
        "last_seen": device.get("last_seen", ""),
        **((client_ips or {}).get(device.get("mita_username"), {})),
    }


def public_user(user, client_ips=None):
    base = get_settings().get("subscription_base_url", "").rstrip("/")
    return {
        "username": user["username"],
        "allow_private_ip": bool(user.get("allow_private_ip", False)),
        "allow_loopback_ip": bool(user.get("allow_loopback_ip", False)),
        "subscription_url": base + "/sub/" + user["token"],
        "legacy_enabled": bool(user.get("legacy_enabled", True)),
        "default_password": user.get("password") == PLACEHOLDER_PASSWORD,
        "device_limit": int(user.get("device_limit", 0) or 0),
        "devices": [public_device(d, client_ips) for d in user.get("devices", [])],
    }


def _header(headers, name, max_len=256):
    return str(headers.get(name, "") or "").strip()[:max_len]


def _new_device(user, hwid, headers):
    device_id = secrets.token_hex(8)
    return {
        "id": device_id,
        "hwid": hwid,
        "mita_username": "dev_" + secrets.token_hex(12),
        "password": secrets.token_urlsafe(24),
        "os": _header(headers, "x-device-os", 80),
        "os_version": _header(headers, "x-ver-os", 80),
        "model": _header(headers, "x-device-model", 120),
        "user_agent": _header(headers, "user-agent", 200),
        "first_seen": utc_now(),
        "last_seen": utc_now(),
    }


def resolve_subscription(token, headers):
    response_headers = {"x-hwid-active": "true"}
    raw_hwid = _header(headers, "x-hwid", 128)
    hwid = raw_hwid if HWID_RE.fullmatch(raw_hwid) else ""

    with LOCK:
        users = get_users()
        user = next(
            (u for u in users if secrets.compare_digest(str(u.get("token", "")), token)),
            None,
        )
        if not user:
            return None, None, {}, HTTPStatus.NOT_FOUND, "subscription not found"

        if not hwid:
            if user.get("legacy_enabled", True):
                credential = {
                    "username": user["username"],
                    "password": user["password"],
                    "label": user["username"],
                }
                return user, credential, response_headers, None, None

            # Only advertise "HWID not supported" when HWID is actually
            # required. Clash Mi treats this header pair as a hard error.
            response_headers["x-hwid-not-supported"] = "true"
            return None, None, response_headers, HTTPStatus.NOT_FOUND, "HWID is required for this subscription"

        devices = user.setdefault("devices", [])
        device = next((d for d in devices if secrets.compare_digest(str(d.get("hwid", "")), hwid)), None)
        if device:
            changed = False
            metadata = {
                "os": _header(headers, "x-device-os", 80),
                "os_version": _header(headers, "x-ver-os", 80),
                "model": _header(headers, "x-device-model", 120),
                "user_agent": _header(headers, "user-agent", 200),
            }
            for key, value in metadata.items():
                if value and device.get(key) != value:
                    device[key] = value
                    changed = True
            device["last_seen"] = utc_now()
            changed = True
            if changed:
                write_json(USERS_PATH, users)
            credential = {
                "username": device["mita_username"],
                "password": device["password"],
                "label": device_display_name(device),
            }
            return user, credential, response_headers, None, None

        limit = int(user.get("device_limit", 0) or 0)
        if limit > 0 and len(devices) >= limit:
            response_headers["x-hwid-max-devices-reached"] = "true"
            response_headers["x-hwid-limit"] = "true"
            return None, None, response_headers, HTTPStatus.NOT_FOUND, "device limit reached"

        previous = copy.deepcopy(users)
        device = _new_device(user, hwid, headers)
        devices.append(device)
        try:
            persist_and_reload(USERS_PATH, users, previous)
        except MitaReloadError as exc:
            return None, None, response_headers, HTTPStatus.SERVICE_UNAVAILABLE, str(exc)

        credential = {
            "username": device["mita_username"],
            "password": device["password"],
            "label": device_display_name(device),
        }
        return user, credential, response_headers, None, None


# The admin page and its modules. Compose bind-mounts mita/web from the checkout here, so a
# frontend-only deploy is a `git merge` without an image rebuild; both are read per request.
WEB_DIR = Path(__file__).with_name("web")

class CommonHandler(BaseHTTPRequestHandler):
    server_version = "mita/1"

    def log_message(self, fmt, *args):
        # Subscription tokens are credentials; never persist them in HTTP logs.
        message = re.sub(r"(/sub/)[A-Za-z0-9_-]{16,}", r"\1[redacted]", fmt % args)
        print("[web] %s - %s" % (self.address_string(), message), flush=True)

    def send_bytes(self, status, content_type, data, headers=None):
        if isinstance(data, str):
            data = data.encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(data)))
        self.send_header("Cache-Control", "no-store")
        for name, value in (headers or {}).items():
            for item in (value if isinstance(value, (tuple, list)) else (value,)):
                self.send_header(name, str(item))
        self.end_headers()
        self.wfile.write(data)

    def send_json(self, status, value, headers=None):
        self.send_bytes(
            status,
            "application/json; charset=utf-8",
            json.dumps(value, ensure_ascii=False),
            headers=headers,
        )

    def send_not_found_page(self):
        self.send_bytes(HTTPStatus.NOT_FOUND, "text/html; charset=utf-8",
                        (WEB_DIR / "not-found.html").read_bytes(),
                        headers={"X-Content-Type-Options": "nosniff"})

    def read_json(self, max_bytes=65536):
        try:
            length = int(self.headers.get("Content-Length", "0"))
        except (TypeError, ValueError) as exc:
            raise ValueError("invalid Content-Length") from exc
        if length < 0 or length > max_bytes:
            raise ValueError("request size is invalid")
        raw = self.rfile.read(length) if length else b"{}"
        try:
            body = json.loads(raw.decode("utf-8"))
        except (UnicodeDecodeError, json.JSONDecodeError) as exc:
            raise ValueError("invalid JSON body") from exc
        if not isinstance(body, dict):
            raise ValueError("JSON body must be an object")
        return body


class ApiError(Exception):
    def __init__(self, status, message):
        super().__init__(message)
        self.status = status
        self.message = message


def admin_allowed_clients():
    extra = os.environ.get("MITA_ADMIN_ALLOWED_IPS", "")
    allowed = {"127.0.0.1", "::1"}
    allowed.update(item.strip() for item in extra.split(",") if item.strip())
    return allowed


def is_allowed_admin_client(address):
    try:
        ip = ipaddress.ip_address(address)
    except ValueError:
        return False
    if getattr(ip, "ipv4_mapped", None):
        ip = ip.ipv4_mapped
    return str(ip) in admin_allowed_clients()


def find_user(users, username):
    user = next((u for u in users if u["username"] == username), None)
    if not user:
        raise ApiError(HTTPStatus.NOT_FOUND, "user not found")
    return user


ADMIN_PAGE_HEADERS = {
    # The page uses inline code and same-origin traffic modules; it is never framed.
    "Content-Security-Policy": (
        "default-src 'none'; script-src 'self' 'unsafe-inline'; style-src 'unsafe-inline'; "
        "img-src 'self' data:; connect-src 'self'; form-action 'self'; "
        "base-uri 'none'; frame-ancestors 'none'"
    ),
    "X-Content-Type-Options": "nosniff",
    "Referrer-Policy": "no-referrer",
}
USER = r"/api/users/(?P<username>[^/]+)"
OUTBOUND = r"/api/outbounds/(?P<name>[^/]+)"
ADMIN_ROUTES = [
    ("GET", r"/?", "page"),
    ("GET", r"/assets/(?P<asset>(?:ui|traffic|users|user-detail|devices|outbounds|routing|router|shell|modal|components|confirm|settings|notifications)\.mjs|vendor/(?:preact|htm)\.mjs)", "asset"),
    ("GET", r"/api/state", "get_state"),
    ("GET", r"/api/traffic", "get_traffic"),
    ("GET", USER + r"/traffic", "get_user_traffic"),
    ("GET", USER + r"/devices/(?P<device_id>[A-Fa-f0-9]{16})/traffic", "get_device_traffic"),
    ("GET", r"/api/log-db-status", "get_log_db"),
    ("GET", r"/api/backup-status", "get_backup"),
    ("POST", r"/api/users", "create_user"),
    ("POST", USER + r"/rotate-token", "rotate_token"),
    ("POST", USER + r"/password", "reset_password"),
    ("PATCH", USER, "update_user"),
    ("PUT", USER + r"/device-settings", "update_user"),  # kept for older UI builds
    ("PUT", r"/api/settings", "update_settings"),
    ("GET", r"/api/notifications", "get_notifications"),
    ("PUT", r"/api/notifications", "update_notifications"),
    ("POST", r"/api/notifications/test", "test_notification"),
    ("GET", r"/api/notifications/smtp", "get_smtp_notifications"),
    ("PUT", r"/api/notifications/smtp", "update_smtp_notifications"),
    ("POST", r"/api/notifications/smtp/test", "test_smtp_notification"),
    ("POST", r"/api/outbounds", "add_outbound"),
    ("POST", r"/api/outbound-subscription", "outbound_subscription"),
    ("POST", r"/api/outbound-candidate/test", "test_outbound_candidate"),
    ("POST", OUTBOUND + r"/subscription", "outbound_subscription"),
    ("POST", OUTBOUND + r"/subscription/source", "outbound_subscription_source"),
    ("POST", r"/api/mita/restart", "restart_mita"),
    ("PUT", OUTBOUND, "update_outbound"),
    ("POST", OUTBOUND + r"/test", "test_outbound"),
    ("DELETE", OUTBOUND, "delete_outbound"),
    ("DELETE", USER + r"/devices/(?P<device_id>[A-Fa-f0-9]{16})", "delete_device"),
    ("DELETE", USER, "delete_user"),
]
ADMIN_ROUTES = [(method, re.compile(pattern), name) for method, pattern, name in ADMIN_ROUTES]


def admin_password():
    password = os.environ.get("MITA_ADMIN_PASSWORD", "")
    return password if len(password) >= 24 else ""


def admin_username():
    return os.environ.get("MITA_ADMIN_USERNAME", "admin") or "admin"


def matches_admin_password(header, password):
    scheme, _, encoded = header.partition(" ")
    if scheme.lower() != "basic":
        return False
    try:
        credentials = base64.b64decode(encoded, validate=True)
    except ValueError:
        return False
    return secrets.compare_digest(credentials, f"{admin_username()}:{password}".encode("utf-8"))


ADMIN_SESSION_SECONDS = 12 * 60 * 60
ADMIN_SESSION_COOKIE = "mita_session"


def admin_session_token(password, expires):
    payload = f"v1.{expires}"
    signature = hmac.new(password.encode("utf-8"),
                         (payload + ":" + admin_username()).encode("utf-8"), hashlib.sha256).hexdigest()
    return f"{payload}.{signature}"


def valid_admin_session(cookie, password):
    value = next((part.strip().partition("=")[2] for part in cookie.split(";")
                  if part.strip().startswith(ADMIN_SESSION_COOKIE + "=")), "")
    match = re.fullmatch(r"v1\.(\d{10})\.([0-9a-f]{64})", value)
    if not match:
        return False
    expires = int(match.group(1))
    return int(time.time()) < expires <= int(time.time()) + ADMIN_SESSION_SECONDS and hmac.compare_digest(
        value, admin_session_token(password, expires))


class AdminHandler(CommonHandler):
    def do_GET(self):
        self.dispatch("GET")

    def do_POST(self):
        self.dispatch("POST")

    def do_PUT(self):
        self.dispatch("PUT")

    def do_PATCH(self):
        self.dispatch("PATCH")

    def do_DELETE(self):
        self.dispatch("DELETE")

    def dispatch(self, method):
        if not is_allowed_admin_client(self.client_address[0]):
            self.send_json(HTTPStatus.FORBIDDEN, {"error": "the admin UI only answers local requests (use an SSH tunnel)"})
            return
        password = admin_password()
        if not password:
            self.send_json(HTTPStatus.SERVICE_UNAVAILABLE, {"error": "admin password is not configured"})
            return
        path = urllib.parse.urlparse(self.path).path
        if path == "/login" and method == "GET":
            if self.is_admin_authenticated(password):
                self.redirect_to("/")
            else:
                self.send_bytes(HTTPStatus.OK, "text/html; charset=utf-8",
                                (WEB_DIR / "login.html").read_bytes(), headers=ADMIN_PAGE_HEADERS)
            return
        if path == "/api/login" and method == "POST":
            if self.headers.get("Content-Type", "").split(";")[0].strip().lower() != "application/json":
                self.send_json(HTTPStatus.UNSUPPORTED_MEDIA_TYPE, {"error": "Content-Type must be application/json"})
                return
            try:
                body = self.read_json(max_bytes=4096)
                candidate = body.get("password", "")
            except ValueError as exc:
                self.send_json(HTTPStatus.BAD_REQUEST, {"error": str(exc)})
                return
            username = body.get("username", "") if isinstance(body, dict) else ""
            if (not isinstance(username, str) or not isinstance(candidate, str)
                    or not secrets.compare_digest(username, admin_username())
                    or not secrets.compare_digest(candidate, password)):
                self.send_json(HTTPStatus.UNAUTHORIZED, {"error": "Incorrect username or password"})
                return
            expires = int(time.time()) + ADMIN_SESSION_SECONDS
            self.send_json(HTTPStatus.OK, {"ok": True}, headers={"Set-Cookie":
                f"{ADMIN_SESSION_COOKIE}={admin_session_token(password, expires)}; Path=/; HttpOnly; SameSite=Strict; Max-Age={ADMIN_SESSION_SECONDS}"})
            return
        if not self.is_admin_authenticated(password):
            if path == "/" and method == "GET":
                self.send_bytes(HTTPStatus.OK, "text/html; charset=utf-8",
                                (WEB_DIR / "login.html").read_bytes(), headers=ADMIN_PAGE_HEADERS)
            else:
                self.send_json(HTTPStatus.UNAUTHORIZED, {"error": "admin credentials required"})
            return
        if path == "/api/logout" and method == "POST":
            if self.headers.get("Content-Type", "").split(";")[0].strip().lower() != "application/json":
                self.send_json(HTTPStatus.UNSUPPORTED_MEDIA_TYPE, {"error": "Content-Type must be application/json"})
                return
            self.send_json(HTTPStatus.OK, {"ok": True}, headers={"Set-Cookie": [
                f"{ADMIN_SESSION_COOKIE}=; Path=/; HttpOnly; SameSite=Strict; Max-Age=0",
                f"{ADMIN_SESSION_COOKIE}=; Path=/admin; HttpOnly; SameSite=Strict; Max-Age=0",
            ]})
            return
        matches = [(m, r.fullmatch(path), name) for m, r, name in ADMIN_ROUTES]
        matches = [(m, match, name) for m, match, name in matches if match]
        route = next(((match, name) for m, match, name in matches if m == method), None)
        if not route:
            if matches:
                allow = ", ".join(sorted({m for m, _, _ in matches}))
                self.send_json(HTTPStatus.METHOD_NOT_ALLOWED, {"error": "method not allowed"}, headers={"Allow": allow})
            else:
                if method == "GET" and not path.startswith("/api/"):
                    self.send_not_found_page()
                else:
                    self.send_json(HTTPStatus.NOT_FOUND, {"error": "not found"})
            return
        if method != "GET":
            # A JSON media type cannot be sent cross-site without a CORS preflight,
            # which this server never approves; this blocks form-based CSRF.
            content_type = self.headers.get("Content-Type", "").split(";")[0].strip().lower()
            if content_type != "application/json":
                self.send_json(HTTPStatus.UNSUPPORTED_MEDIA_TYPE, {"error": "Content-Type must be application/json"})
                return
        match, name = route
        params = {key: urllib.parse.unquote(value) for key, value in match.groupdict().items()}
        try:
            result = getattr(self, "route_" + name)(**params)
        except ApiError as exc:
            self.send_json(exc.status, {"error": exc.message})
        except ValueError as exc:
            self.send_json(HTTPStatus.BAD_REQUEST, {"error": str(exc)})
        except (MitaReloadError, StateError) as exc:
            self.send_json(HTTPStatus.SERVICE_UNAVAILABLE, {"error": str(exc)})
        except Exception as exc:  # Never drop the connection without a response.
            print(f"[web] {method} {path} failed: {exc!r}", flush=True)
            self.send_json(HTTPStatus.INTERNAL_SERVER_ERROR, {"error": "internal error"})
        else:
            if result is not None:
                status, payload = result
                self.send_json(status, payload)

    def is_admin_authenticated(self, password):
        return (matches_admin_password(self.headers.get("Authorization", ""), password)
                or valid_admin_session(self.headers.get("Cookie", ""), password))

    def redirect_to(self, path):
        self.send_bytes(HTTPStatus.SEE_OTHER, "text/plain; charset=utf-8", "", headers={"Location": path})

    # ----- read-only -----
    def route_page(self):
        page = (WEB_DIR / "admin.html").read_bytes()
        self.send_bytes(HTTPStatus.OK, "text/html; charset=utf-8", page, headers=ADMIN_PAGE_HEADERS)

    def route_asset(self, asset):
        data = (WEB_DIR / "assets" / asset).read_bytes()
        self.send_bytes(HTTPStatus.OK, "text/javascript; charset=utf-8", data,
                        headers={"X-Content-Type-Options": "nosniff"})

    def route_get_state(self):
        settings = get_settings()
        users = get_users()
        client_ips = admin_client_ips(users, settings)
        return HTTPStatus.OK, {
            "users": [public_user(u, client_ips) for u in users],
            "settings": admin_settings(settings),
            "outbound_enabled": True,
            "sing_box_available": sing_box_available(),
            "sing_box_running": sing_box_available() and SING_BOX.running(),
            "outbound_health": dict(OUTBOUND_HEALTH),
            "restart_pending": restart_pending(settings),
            "geo_dat": geo_dat_status(),
            "routing_active": routing_active(settings),
            "sing_box_route": (sing_box_config_or_none(settings) or {}).get("route"),
            "hysteria2": hysteria2_status(),
        }

    def route_get_traffic(self):
        try:
            return HTTPStatus.OK, {"users": get_traffic_view()}
        except (RuntimeError, subprocess.SubprocessError, OSError) as exc:
            raise ApiError(HTTPStatus.SERVICE_UNAVAILABLE, str(exc)) from exc

    def route_get_user_traffic(self, username):
        user = find_user(get_users(), username)
        try:
            return HTTPStatus.OK, {"buckets": get_traffic_history(user_traffic_accounts(user))}
        except (RuntimeError, subprocess.SubprocessError, OSError) as exc:
            raise ApiError(HTTPStatus.SERVICE_UNAVAILABLE, "Daily traffic is unavailable. Try again.") from exc

    def route_get_device_traffic(self, username, device_id):
        user = find_user(get_users(), username)
        account = next((device.get("mita_username") for device in user.get("devices", [])
                        if device.get("id") == device_id), None)
        if not account:
            raise ApiError(HTTPStatus.NOT_FOUND, "device not found")
        try:
            return HTTPStatus.OK, {"buckets": get_traffic_history([account])}
        except (RuntimeError, subprocess.SubprocessError, OSError) as exc:
            raise ApiError(HTTPStatus.SERVICE_UNAVAILABLE, "Daily traffic is unavailable. Try again.") from exc

    def route_get_log_db(self):
        return HTTPStatus.OK, {"status": get_log_db_status()}

    def route_get_backup(self):
        return HTTPStatus.OK, {"status": get_backup_status()}

    def route_get_notifications(self):
        return HTTPStatus.OK, public_telegram_settings(telegram_settings())

    def route_update_notifications(self):
        body = self.read_json()
        with LOCK:
            saved = notification_settings()
            settings = telegram_settings(saved)
            settings["enabled"] = parse_bool(body, "enabled", settings["enabled"])
            for key in ("bot_token", "outbound"):
                if key in body:
                    if not isinstance(body[key], str):
                        raise ValueError(f"{key} must be a string")
                    settings[key] = body[key].strip()
            if "chat_ids" in body:
                if not isinstance(body["chat_ids"], list):
                    raise ValueError("chat_ids must be an array")
                settings["chat_ids"] = normalize_telegram_chat_ids(body["chat_ids"])
            elif "chat_id" in body:
                if not isinstance(body["chat_id"], str):
                    raise ValueError("chat_id must be a string")
                settings["chat_ids"] = normalize_telegram_chat_ids(body["chat_id"])
            if "outbound" in body and settings["outbound"] and not any(
                entry["name"] == settings["outbound"] for entry in outbound_entries(get_settings())
            ):
                raise ValueError("select an existing outbound for Telegram")
            validate_telegram_settings(settings)
            write_json(NOTIFICATIONS_PATH, {**{key: value for key, value in saved.items() if key != "chat_id"}, **settings})
        return HTTPStatus.OK, public_telegram_settings(settings)

    def route_test_notification(self):
        self.read_json()
        try:
            send_telegram_message(telegram_settings(), "Mita: Telegram test notification.")
        except OSError as exc:
            raise ApiError(HTTPStatus.BAD_GATEWAY, str(exc)) from None
        return HTTPStatus.OK, {"sent": True}

    def route_get_smtp_notifications(self):
        return HTTPStatus.OK, public_smtp_settings(smtp_settings())

    def route_update_smtp_notifications(self):
        body = self.read_json()
        with LOCK:
            saved = notification_settings()
            settings = smtp_settings(saved)
            settings["enabled"] = parse_bool(body, "enabled", settings["enabled"])
            settings["port"] = parse_int(body, "port", settings["port"], 1, 65535)
            for key in ("host", "security", "username", "password", "sender", "recipient"):
                if key in body:
                    value = body[key]
                    if not isinstance(value, str) or len(value) > 1024 or any(c in value for c in "\r\n\x00"):
                        raise ValueError(f"invalid SMTP {key}")
                    settings[key] = value if key == "password" else value.strip()
            if "username" in body and not settings["username"] and "password" not in body:
                settings["password"] = ""
            validate_smtp_settings(settings)
            write_json(NOTIFICATIONS_PATH, {**saved, "smtp": settings})
        return HTTPStatus.OK, public_smtp_settings(settings)

    def route_test_smtp_notification(self):
        self.read_json()
        try:
            send_smtp_message(smtp_settings(), "Mita: SMTP test notification.")
        except OSError as exc:
            raise ApiError(HTTPStatus.BAD_GATEWAY, str(exc)) from None
        return HTTPStatus.OK, {"sent": True}

    # ----- users -----
    def route_create_user(self):
        body = self.read_json()
        username = body.get("username", "")
        username = username.strip() if isinstance(username, str) else ""
        if not USERNAME_RE.fullmatch(username):
            raise ValueError("username must contain only A-Z, a-z, 0-9, _, . or -")
        password, generated = parse_password(body)
        with LOCK:
            settings = get_settings()
            users = get_users()
            if any(u["username"] == username for u in users):
                raise ValueError("user already exists")
            previous = copy.deepcopy(users)
            user = {
                "username": username,
                "password": password,
                "allow_private_ip": parse_bool(body, "allow_private_ip", bool(settings.get("default_allow_private_ip", False))),
                "allow_loopback_ip": parse_bool(body, "allow_loopback_ip", bool(settings.get("default_allow_loopback_ip", False))),
                "token": secrets.token_urlsafe(24),
                "legacy_enabled": parse_bool(body, "legacy_enabled", True),
                "device_limit": 0,
                "devices": [],
            }
            users.append(user)
            reload_output = persist_and_reload(USERS_PATH, users, previous)
            result = public_user(user)
        return HTTPStatus.CREATED, {
            "user": result,
            "generated_password": generated or None,
            "mita_reloaded": True,
            "mita_output": reload_output,
        }

    def route_rotate_token(self, username):
        with LOCK:
            users = get_users()
            user = find_user(users, username)
            user["token"] = secrets.token_urlsafe(24)
            write_json(USERS_PATH, users)  # Tokens are not part of the mita config.
            result = public_user(user)
        return HTTPStatus.OK, {"user": result}

    def route_reset_password(self, username):
        body = self.read_json()
        password, generated = parse_password(body)
        with LOCK:
            users = get_users()
            user = find_user(users, username)
            previous = copy.deepcopy(users)
            user["password"] = password
            if user.get("legacy_enabled", True):
                persist_and_reload(USERS_PATH, users, previous)
            else:  # Password is only used by the legacy credential.
                write_json(USERS_PATH, users)
            result = public_user(user)
        return HTTPStatus.OK, {"user": result, "generated_password": generated or None}

    def route_update_user(self, username):
        body = self.read_json()
        with LOCK:
            users = get_users()
            user = find_user(users, username)
            previous = copy.deepcopy(users)
            before = {k: bool(user.get(k, d)) for k, d in
                      (("allow_private_ip", False), ("allow_loopback_ip", False), ("legacy_enabled", True))}
            after = {k: parse_bool(body, k, v) for k, v in before.items()}
            limit = parse_int(body, "device_limit", int(user.get("device_limit", 0) or 0), 0, 100)
            if limit > 0 and len(user.get("devices", [])) > limit:
                raise ValueError("device_limit is lower than the number of registered devices")
            if "proxy_outbound" in body:
                raise ValueError("per-user outbound assignment is no longer supported")
            user.update(after)
            user["device_limit"] = limit
            if after != before:
                persist_and_reload(USERS_PATH, users, previous)
            else:
                write_json(USERS_PATH, users)
            result = public_user(user)
        return HTTPStatus.OK, {"user": result}

    def route_delete_device(self, username, device_id):
        with LOCK:
            users = get_users()
            user = find_user(users, username)
            devices = user.get("devices", [])
            if not any(d.get("id") == device_id for d in devices):
                raise ApiError(HTTPStatus.NOT_FOUND, "device not found")
            if not user.get("legacy_enabled", True) and len(devices) == 1:
                raise ValueError("enable legacy access before removing the last device")
            previous = copy.deepcopy(users)
            user["devices"] = [d for d in devices if d.get("id") != device_id]
            persist_and_reload(USERS_PATH, users, previous)
            result = public_user(user)
        return HTTPStatus.OK, {"deleted": device_id, "user": result}

    def route_delete_user(self, username):
        with LOCK:
            users = get_users()
            find_user(users, username)
            new_users = [u for u in users if u["username"] != username]
            if not new_users:
                raise ValueError("at least one user must remain")
            reload_output = persist_and_reload(USERS_PATH, new_users, users)
        return HTTPStatus.OK, {"deleted": username, "mita_reloaded": True, "mita_output": reload_output}

    # ----- settings -----
    def route_restart_mita(self):
        try:
            output = restart_mita()
        except (MitaReloadError, ValueError, OSError, subprocess.TimeoutExpired) as exc:
            raise ApiError(HTTPStatus.SERVICE_UNAVAILABLE, f"Mita restart failed: {exc}") from exc
        return HTTPStatus.OK, {"restarted": True, "mita_output": output}

    def require_sing_box(self):
        if not sing_box_available():
            raise ApiError(HTTPStatus.NOT_FOUND, "outbounds are only available in the Linux image")

    def outbound_from_body(self):
        body = self.read_json(max_bytes=OUTBOUND_MAX_BYTES * 3)
        outbound, suggested = parse_outbound_config(body.get("config"))
        return body, outbound, suggested

    def apply_outbounds(self, settings, previous_settings):
        managed_egress(settings)
        apply_routing(settings, previous_settings)

    def saved_subscription_entry(self, name):
        with LOCK:
            entry = next((e for e in outbound_entries(get_settings()) if e["name"] == name), None)
        if entry is None or not entry.get("subscription"):
            raise ApiError(HTTPStatus.NOT_FOUND, "saved subscription not found")
        return entry

    def route_outbound_subscription_source(self, name):
        self.require_sing_box()
        self.read_json(max_bytes=1024)
        binding = self.saved_subscription_entry(name)["subscription"]
        self.send_json(HTTPStatus.OK, {key: binding.get(key, "") for key in ("url", "headers")},
                       headers={"Cache-Control": "no-store"})

    def route_outbound_subscription(self, name=None):
        self.require_sing_box()
        body = self.read_json(max_bytes=32768)
        binding = None
        if name is not None:
            entry = self.saved_subscription_entry(name)
            binding = entry["subscription"]
            body = binding
        url = body.get("url")
        headers = parse_subscription_headers(body.get("headers", ""))
        result = parse_subscription_servers(
            fetch_outbound_subscription(url.strip() if isinstance(url, str) else url, headers)
        )
        if binding:
            try:
                config = selected_subscription_config(result, binding, entry["outbound"])
                result["active_index"] = next(
                    i for i, server in enumerate(result["servers"])
                    if server["selector"] == binding["selector"] and server["config"] == config
                )
            except ValueError:
                result["active_index"] = None
        self.send_json(HTTPStatus.OK, result, headers={"Cache-Control": "no-store"})

    def route_test_outbound_candidate(self):
        self.require_sing_box()
        _, outbound, _ = self.outbound_from_body()
        if not PREVIEW_PROBE_LOCK.acquire(blocking=False):
            raise ApiError(HTTPStatus.SERVICE_UNAVAILABLE, "another unsaved server is being tested")
        try:
            return HTTPStatus.OK, {"health": probe_unsaved_outbound(outbound)}
        finally:
            PREVIEW_PROBE_LOCK.release()

    def route_add_outbound(self):
        self.require_sing_box()
        body, outbound, suggested = self.outbound_from_body()
        name = body.get("name") or suggested
        if not valid_outbound_name(name.strip() if isinstance(name, str) else name):
            raise ValueError("enter a name of up to 64 printable characters")
        name = name.strip()
        with LOCK:
            settings = get_settings()
            previous_settings = copy.deepcopy(settings)
            previous = outbound_entries(settings)
            if len(previous) >= SING_BOX_MAX_OUTBOUNDS:
                raise ValueError(f"at most {SING_BOX_MAX_OUTBOUNDS} outbounds are supported")
            if name in {entry["name"] for entry in previous} or name == ROUTER_NAME:
                raise ValueError(f"an outbound named {name!r} already exists")
            entry = {"name": name, "outbound": outbound, "port": allocate_outbound_port(previous),
                     "password": secrets.token_urlsafe(24)}
            if body.get("subscription") is not None:
                entry["subscription"] = subscription_binding(body["subscription"])
            settings["outbounds"] = previous + [entry]
            self.apply_outbounds(settings, previous_settings)
            pending = restart_pending(settings)
        # Policies can use it immediately once sing-box has applied its config.
        return HTTPStatus.CREATED, {"outbound": public_outbound(entry), "restart_required": pending,
                                    "health": check_outbound(name)}

    def route_update_outbound(self, name):
        self.require_sing_box()
        body, outbound, _ = self.outbound_from_body()
        with LOCK:
            settings = get_settings()
            previous_settings = copy.deepcopy(settings)
            previous = outbound_entries(settings)
            entry = next((e for e in previous if e["name"] == name), None)
            if entry is None:
                raise ApiError(HTTPStatus.NOT_FOUND, "outbound not found")
            same_config = entry["outbound"] == outbound
            entry = dict(entry, outbound=outbound)
            selection = body.get("subscription")
            if isinstance(selection, dict) and selection.get("stored") is True:
                binding = entry.get("subscription")
                if not binding:
                    raise ApiError(HTTPStatus.NOT_FOUND, "saved subscription not found")
                options = {key: selection[key] for key in ("selector", "server_name", "refresh") if key in selection}
                updated = subscription_binding({**binding, **options})
                if "selector" in options:
                    if "server_name" not in options:
                        updated.pop("server_name", None)
                    entry["subscription"] = updated
                elif same_config:
                    entry["subscription"] = {**binding, "refresh": updated["refresh"]}
                    if "server_name" in options:
                        entry["subscription"]["server_name"] = updated["server_name"]
                else:
                    entry.pop("subscription")
            elif selection is not None:
                entry["subscription"] = subscription_binding(selection)
            elif "subscription" in body or not same_config:
                entry.pop("subscription", None)
            settings["outbounds"] = [entry if e["name"] == name else e for e in previous]
            self.apply_outbounds(settings, previous_settings)
        # Same local port and credentials: only sing-box restarts, Mita keeps running.
        return HTTPStatus.OK, {"outbound": public_outbound(entry), "restart_required": False,
                               "health": check_outbound(name)}

    def route_test_outbound(self, name):
        self.require_sing_box()
        result = check_outbound(name)
        if result is None:
            raise ApiError(HTTPStatus.NOT_FOUND, "outbound not found")
        return HTTPStatus.OK, {"health": result}

    def route_delete_outbound(self, name):
        self.require_sing_box()
        with LOCK:
            settings = get_settings()
            previous_settings = copy.deepcopy(settings)
            previous = outbound_entries(settings)
            if not any(e["name"] == name for e in previous):
                raise ApiError(HTTPStatus.NOT_FOUND, "outbound not found")
            settings["outbounds"] = [e for e in previous if e["name"] != name]
            self.apply_outbounds(settings, previous_settings)
            pending = restart_pending(settings)
        OUTBOUND_HEALTH.pop(name, None)
        return HTTPStatus.OK, {"deleted": name, "restart_required": pending}

    def route_update_settings(self):
        body = self.read_json(max_bytes=4 * 1024 * 1024)  # domain lists can be large
        downloaded = {}
        if "egress" in body or "geo_sources" in body:
            # Download lists that are new or whose source changed before taking the lock;
            # a large geosite.dat can take a while.
            current = get_settings()
            sources = normalize_geo_sources(body["geo_sources"]) if "geo_sources" in body \
                else current.get("geo_sources") or {}
            if "egress" in body:
                rules = (body["egress"].get("rules") if isinstance(body["egress"], dict) else None) or []
                items = policy_geo_urls({"egress": {"rules": [
                    dict(rule, geoUrls=normalize_geo_urls(rule["geoUrls"]))
                    for rule in rules if isinstance(rule, dict) and "geoUrls" in rule
                ]}})
            else:
                items = policy_geo_urls(current)
            for item in stale_geo_snapshots(items, current.get("geo_snapshots", {}), sources):
                downloaded[item] = download_geo_snapshot(item, sources)
        with LOCK:
            settings = get_settings()
            previous = copy.deepcopy(settings)
            host = body.get("public_mieru_host", settings.get("public_mieru_host", ""))
            host = host.strip() if isinstance(host, str) else ""
            if not host or "/" in host or any(c.isspace() for c in host) or len(host) > 253:
                raise ValueError("invalid public_mieru_host")
            port = parse_int(body, "public_mieru_port", int(settings.get("public_mieru_port", 8443)), 1, 65535)
            base = normalize_base_url(body.get("subscription_base_url", settings.get("subscription_base_url", "")))
            old_log_level = str(settings.get("log_level", "INFO"))
            if "log_level" in body:
                log_level = str(body["log_level"]).upper().strip()
                if log_level not in {"FATAL", "ERROR", "WARN", "INFO", "DEBUG", "TRACE"}:
                    raise ValueError("invalid log_level")
                settings["log_level"] = log_level
            if "postgres_dsn" in body:
                postgres_dsn = body["postgres_dsn"]
                if postgres_dsn is None:
                    postgres_dsn = ""
                if not isinstance(postgres_dsn, str):
                    raise ValueError("postgres_dsn must be a string")
                postgres_dsn = postgres_dsn.strip()
                if len(postgres_dsn) > 4096:
                    raise ValueError("postgres_dsn is too long")
                settings["postgres_dsn"] = postgres_dsn
            if "contact_email" in body:
                settings["contact_email"] = normalize_contact_email(body["contact_email"])
            if "hysteria2_enabled" in body:
                if not isinstance(body["hysteria2_enabled"], bool):
                    raise ValueError("hysteria2_enabled must be a boolean")
                settings["hysteria2_enabled"] = body["hysteria2_enabled"]
            if "hysteria2_host" in body or "hysteria2_sni" in body:
                for key in ("hysteria2_host", "hysteria2_sni"):
                    value = body.get(key, settings.get(key, ""))
                    if not isinstance(value, str) or len(value) > 253 or any(c.isspace() for c in value) or "/" in value:
                        raise ValueError(f"invalid {key}")
                    settings[key] = value.strip()
            if "hysteria2_port" in body:
                settings["hysteria2_port"] = parse_int(body, "hysteria2_port", 443, 1, 65535)
            if "postgres_outbound" in body:
                via = body["postgres_outbound"] or ""
                if not isinstance(via, str):
                    raise ValueError("postgres_outbound must be an outbound name or empty")
                settings["postgres_outbound"] = via

            if "geo_sources" in body:
                settings["geo_sources"] = normalize_geo_sources(body["geo_sources"])
                snapshots = {**settings.get("geo_snapshots", {}), **downloaded}
                if stale_geo_snapshots(policy_geo_urls(settings), snapshots, settings["geo_sources"]):
                    raise ValueError("a Geo list changed while saving; save again")
                settings["geo_snapshots"] = snapshots
            if "egress" in body:
                settings["egress"] = normalize_egress(
                    body["egress"], extra_proxy_names=egress_extra_proxy_names(settings))
                used = set(policy_geo_urls(settings))
                snapshots = {**settings.get("geo_snapshots", {}), **downloaded}
                if stale_geo_snapshots(used, snapshots, settings.get("geo_sources") or {}):
                    raise ValueError("a Geo list changed while saving; save again")
                settings["geo_snapshots"] = {url: snap for url, snap in snapshots.items() if url in used}
            if "routing_final" in body:
                settings["routing_final"] = normalize_routing_final(body["routing_final"], settings)
            routing_changed = any(
                key in body for key in ("egress", "geo_sources", "routing_final", "postgres_outbound")) or (
                "postgres_dsn" in body and bool(settings.get("postgres_outbound")))
            if routing_changed:
                managed_egress(settings)

            settings["public_mieru_host"] = host
            settings["public_mieru_port"] = port
            settings["subscription_base_url"] = base
            reload_output = ""
            if routing_changed:
                # Policies live in sing-box: restart it with the new rules (Mita keeps running).
                apply_routing(settings, previous)
            if settings.get("log_level", "INFO") != old_log_level:
                try:
                    reload_output = persist_and_reload(SETTINGS_PATH, settings, previous)
                except MitaReloadError:
                    if routing_changed:  # settings were restored; bring sing-box back as well
                        try:
                            apply_routing(previous, settings)
                        except (ValueError, OSError) as exc:
                            print(f"[web] could not restore the previous awgm-box routing: {exc}", flush=True)
                    raise
            elif not routing_changed:
                write_json(SETTINGS_PATH, settings)
            if routing_changed:
                prune_geo_rule_sets(settings)
            pending = restart_pending(settings)

        return HTTPStatus.OK, {
            "settings": admin_settings(settings),
            "restart_required": pending,
            "mita_reloaded": settings.get("log_level", "INFO") != old_log_level,
            "mita_output": reload_output,
        }


class SubscriptionHandler(CommonHandler):
    def do_GET(self):
        try:
            self.handle_subscription()
        except StateError as exc:
            print(f"[web] subscription unavailable: {exc}", flush=True)
            self.send_json(HTTPStatus.SERVICE_UNAVAILABLE, {"error": "subscription service unavailable"})
        except Exception as exc:
            print(f"[web] subscription request failed: {exc!r}", flush=True)
            self.send_json(HTTPStatus.INTERNAL_SERVER_ERROR, {"error": "internal error"})

    def handle_subscription(self):
        parsed = urllib.parse.urlparse(self.path)
        path = parsed.path

        asset_match = re.fullmatch(
            r"/sub/([A-Za-z0-9_-]{16,})/assets/(subscription\.mjs|vendor/(?:preact|htm)\.mjs)",
            path,
        )
        if asset_match:
            token, asset_name = asset_match.groups()
            if not find_user_by_token(token):
                self.send_json(HTTPStatus.NOT_FOUND, {"error": "subscription not found"})
                return
            asset_path = WEB_DIR / "assets" / asset_name
            try:
                source = asset_path.read_bytes()
            except OSError:
                self.send_json(HTTPStatus.NOT_FOUND, {"error": "asset not found"})
                return
            self.send_bytes(HTTPStatus.OK, "text/javascript; charset=utf-8", source,
                            headers={"X-Content-Type-Options": "nosniff"})
            return

        download_match = re.fullmatch(
            r"/sub/([A-Za-z0-9_-]{16,})/download/([a-z0-9-]+)/([a-z0-9-]+)",
            path,
        )
        if download_match:
            token, client_id, target_id = download_match.groups()
            if not find_user_by_token(token):
                self.send_json(HTTPStatus.NOT_FOUND, {"error": "subscription not found"})
                return
            try:
                location = resolve_github_download(client_id, target_id)
            except ValueError as exc:
                self.send_json(HTTPStatus.NOT_FOUND, {"error": str(exc)})
                return
            except RuntimeError as exc:
                self.send_json(HTTPStatus.BAD_GATEWAY, {"error": str(exc)})
                return

            self.send_response(HTTPStatus.FOUND)
            self.send_header("Location", location)
            self.send_header("Cache-Control", "no-store")
            self.end_headers()
            return

        m = re.fullmatch(r"/sub/([A-Za-z0-9_-]{16,})", path)
        if not m:
            if self.headers.get("Sec-Fetch-Dest", "").lower() == "document":
                self.send_not_found_page()
            else:
                self.send_json(HTTPStatus.NOT_FOUND, {"error": "not found"})
            return

        token = m.group(1)
        query = urllib.parse.parse_qs(parsed.query)
        force_raw = query.get("raw", ["0"])[0] == "1"
        force_web = query.get("web", ["0"])[0] == "1"
        accept = self.headers.get("Accept", "").lower()
        fetch_mode = self.headers.get("Sec-Fetch-Mode", "").lower()
        fetch_dest = self.headers.get("Sec-Fetch-Dest", "").lower()

        # Do not use Accept alone here. Many HTTP clients send */*, and some
        # embedded clients may advertise text/html. Browser top-level
        # navigations are much more reliably identified by Fetch Metadata.
        browser_navigation = fetch_mode == "navigate" or fetch_dest == "document"
        wants_html = force_web or (
            not force_raw
            and browser_navigation
            and "text/html" in accept
        )

        if wants_html:
            user = find_user_by_token(token)
            if not user:
                self.send_not_found_page()
                return
            try:
                page = render_subscription_page(user, self.headers)
            except OSError as exc:
                self.send_json(HTTPStatus.INTERNAL_SERVER_ERROR, {"error": str(exc)})
                return
            self.send_bytes(HTTPStatus.OK, "text/html; charset=utf-8", page,
                            headers=subscription_page_headers(page))
            return

        user, credential, response_headers, error_status, error_message = resolve_subscription(
            token,
            self.headers,
        )
        if error_status is not None:
            self.send_json(error_status, {"error": error_message}, headers=response_headers)
            return

        self.send_bytes(
            HTTPStatus.OK,
            "text/yaml; charset=utf-8",
            subscription_yaml(user, credential),
            headers=response_headers,
        )


class HysteriaAuthHandler(CommonHandler):
    """Local-only HTTP authentication endpoint. It never registers new HWIDs."""

    def log_message(self, format, *args):
        pass  # The URL contains a secret and must not appear in logs.

    def do_POST(self):
        expected = get_settings().get("hysteria2_auth_secret", "")
        path = urllib.parse.urlsplit(self.path).path
        prefix = "/auth/"
        if not expected or not path.startswith(prefix) or not secrets.compare_digest(path[len(prefix):], expected):
            self.send_json(HTTPStatus.NOT_FOUND, {"error": "not found"})
            return
        try:
            length = int(self.headers.get("Content-Length", "0"))
            if not 0 < length <= 8192:
                raise ValueError("bad request size")
            data = json.loads(self.rfile.read(length))
            account_id = hy2_authenticate(data.get("auth") if isinstance(data, dict) else None)
            if account_id:
                remember_hy2_client_ip(account_id, data.get("addr"))
        except (ValueError, UnicodeDecodeError, StateError) as exc:
            account_id = None
        self.send_json(HTTPStatus.OK, {"ok": bool(account_id), "id": account_id or ""},
                       headers={"Cache-Control": "no-store"})


class Server(ThreadingHTTPServer):
    # The stdlib default backlog of 5 resets connections during short bursts.
    request_queue_size = 64
    daemon_threads = True


def serve():
    admin_host = "127.0.0.1"  # reach it through an SSH tunnel
    admin = Server((admin_host, ADMIN_PORT), AdminHandler)
    sub = Server(("127.0.0.1", SUB_PORT), SubscriptionHandler)
    hy2_auth = Server(("127.0.0.1", HY2_AUTH_PORT), HysteriaAuthHandler)

    stop_bridge = threading.Event()
    load_applied_proxy_outbounds()
    sync_hysteria2_config()

    def shutdown_handler(signum, frame):
        threading.Thread(target=admin.shutdown, daemon=True).start()
        threading.Thread(target=sub.shutdown, daemon=True).start()
        threading.Thread(target=hy2_auth.shutdown, daemon=True).start()

    signal.signal(signal.SIGTERM, shutdown_handler)
    signal.signal(signal.SIGINT, shutdown_handler)

    threading.Thread(target=sub.serve_forever, name="subscription-server", daemon=True).start()
    threading.Thread(target=hy2_auth.serve_forever, name="hysteria2-auth", daemon=True).start()
    threading.Thread(target=hysteria2_config_worker, args=(stop_bridge,), name="hysteria2-config", daemon=True).start()
    threading.Thread(target=hysteria2_traffic_worker, args=(stop_bridge,), name="hysteria2-traffic", daemon=True).start()
    threading.Thread(target=log_db_worker, name="postgres-log-forwarder", daemon=True).start()
    threading.Thread(target=backup_db_worker, name="postgres-backup-worker", daemon=True).start()
    if sing_box_available():
        threading.Thread(target=supervise_sing_box, args=(stop_bridge,), name="awgm-box-supervisor", daemon=True).start()
        threading.Thread(target=geo_refresh_worker, args=(stop_bridge,), name="github-geo-refresh", daemon=True).start()
        threading.Thread(target=outbound_health_worker, args=(stop_bridge,), name="outbound-health", daemon=True).start()
        threading.Thread(target=subscription_refresh_worker, args=(stop_bridge,), name="outbound-subscriptions", daemon=True).start()
    print(f"[web] admin UI listening on {admin_host}:{ADMIN_PORT}", flush=True)
    print(f"[web] subscription server listening on 127.0.0.1:{SUB_PORT}", flush=True)
    try:
        admin.serve_forever()
    finally:
        stop_bridge.set()
        with LOCK:
            SING_BOX.stop()
        admin.server_close()
        sub.server_close()
        hy2_auth.server_close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--init", action="store_true")
    parser.add_argument("--restore-postgres", metavar="BACKUP", help="latest or a numeric backup ID")
    args = parser.parse_args()
    if args.restore_postgres:
        dsn = os.environ.get("MITA_POSTGRES_DSN", "").strip()
        if not dsn:
            parser.error("set MITA_POSTGRES_DSN to the database containing the backup")
        try:
            backup_id = None if args.restore_postgres == "latest" else int(args.restore_postgres)
            identifier = restore_postgres_backup(dsn, backup_id)
        except (ValueError, OSError, RuntimeError, tarfile.TarError) as exc:
            parser.exit(1, f"Restore failed: {exc}\n")
        except Exception:
            parser.exit(1, "Restore failed while reading PostgreSQL. Check the DSN and table access.\n")
        print(f"Restored PostgreSQL backup {identifier}")
        raise SystemExit(0)
    try:
        if not admin_password():
            raise StateError("set MITA_ADMIN_PASSWORD to a password of at least 24 characters")
        initialize()
        if args.init and not os.environ.get("MITA_CONTROL_SOCKET"):
            # In local single-container mode Mita starts right after init.
            record_applied_proxy_outbounds(persist=True)
    except (StateError, ValueError, OSError) as exc:
        parser.exit(1, f"Startup failed: {exc}\n")
    if not args.init:
        serve()
