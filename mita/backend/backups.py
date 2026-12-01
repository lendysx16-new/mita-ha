"""Backup archives of the data directory: scheduled PostgreSQL copies and restore."""
import contextlib
import hashlib
import io
import json
import os
import shutil
import tarfile
import threading
import time

from . import postgres, storage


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
    with storage.LOCK:
        for name in names:
            path = storage.DATA_DIR / name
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

        metrics_root = storage.DATA_DIR / "mita-state"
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
                name = path.relative_to(storage.DATA_DIR).as_posix()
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


def save_postgres_backup(dsn, reason="scheduled"):
    """Persist an atomic compressed snapshot and enforce bounded retention."""
    if postgres.psycopg2 is None:
        raise RuntimeError("psycopg2 is not installed")
    payload, names, digest = build_backup_archive()
    with contextlib.closing(postgres.pg_connect(dsn)) as connection:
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
                    (reason, json.dumps(names), digest, postgres.psycopg2.Binary(payload)),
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


def cleanup_interrupted_restore():
    paths = list(storage.DATA_DIR.iterdir())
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
    with storage.data_directory_lock() as descriptor:
        marker = storage.DATA_DIR / RESTORE_MARKER
        if marker.exists():
            cleanup_interrupted_restore()
        elif any(storage.DATA_DIR.iterdir()):
            raise ValueError("restore requires an empty data directory")
        else:
            marker.touch(mode=0o600, exist_ok=False)
            os.fsync(descriptor)
        try:
            install_backup_archive(payload, dsn)
            (storage.DATA_DIR / RESTORE_STAGE).rmdir()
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
    root = storage.DATA_DIR / RESTORE_STAGE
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
        path.rename(storage.DATA_DIR / path.name)


def restore_postgres_backup(dsn, backup_id):
    if postgres.psycopg2 is None:
        raise RuntimeError("psycopg2 is not installed")
    with contextlib.closing(postgres.pg_connect(dsn, direct=True)) as connection:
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
    if postgres.psycopg2 is None:
        set_backup_status(last_error="psycopg2 is not installed")
        return
    active_dsn = None
    next_backup_at = 0.0
    reason = "startup"
    while True:
        current = storage.get_settings()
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
                last_backup=storage.utc_now(),
                last_reason=result["reason"],
                backup_count=result["count"],
            )
            next_backup_at = time.monotonic() + BACKUP_INTERVAL_SECONDS
            reason = "scheduled"
        except Exception as exc:
            # Do not print exception details or the DSN: backup contains secrets.
            set_backup_status(connected=False, last_error=postgres.db_error_text(exc, dsn))
            # On startup the backup worker can reach this point before awgm-box is ready.
            delay = BACKUP_ROUTE_RETRY_SECONDS if isinstance(exc, postgres.PgRouteError) else BACKUP_RETRY_SECONDS
            next_backup_at = time.monotonic() + delay
        time.sleep(1)
