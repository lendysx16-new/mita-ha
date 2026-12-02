import contextlib
import hashlib
import json
import os
import shutil
import threading
import tempfile
import time

from . import helper, postgres, storage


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
    with tempfile.TemporaryDirectory(prefix="mita-backup-") as directory:
        path = os.path.join(directory, "archive.tar.gz")
        with open(path, "xb") as file:
            os.fchmod(file.fileno(), 0o600)
        try:
            with storage.LOCK:
                result = helper.run("backup-build", {
                    "root": str(storage.DATA_DIR), "output": path, "limit": BACKUP_MAX_UNCOMPRESSED_BYTES,
                })
        except (ValueError, OSError) as exc:
            raise RuntimeError(str(exc)) from exc
        with open(path, "rb") as file:
            payload = file.read()
    return payload, result["names"], result["digest"]


def save_postgres_backup(dsn, reason="scheduled"):
    if postgres.psycopg2 is None:
        raise RuntimeError("psycopg2 is not installed")
    payload, names, digest = build_backup_archive()
    with contextlib.closing(postgres.pg_connect(dsn)) as connection:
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
                pass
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
    with tempfile.TemporaryDirectory(prefix="mita-restore-") as directory:
        path = os.path.join(directory, "archive.tar.gz")
        with open(path, "xb") as file:
            os.fchmod(file.fileno(), 0o600)
            file.write(payload)
        helper.run("backup-install", {
            "root": str(storage.DATA_DIR), "input": path, "dsn": dsn, "limit": BACKUP_MAX_UNCOMPRESSED_BYTES,
        })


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
        if route != active_dsn:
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
            set_backup_status(connected=False, last_error=postgres.db_error_text(exc, dsn))
            delay = BACKUP_ROUTE_RETRY_SECONDS if isinstance(exc, postgres.PgRouteError) else BACKUP_RETRY_SECONDS
            next_backup_at = time.monotonic() + delay
        time.sleep(1)
