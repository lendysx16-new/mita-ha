"""Data directory paths, the global lock and JSON persistence of users and settings."""
import contextlib
import fcntl
import os
import re
import threading
from datetime import datetime, timezone
from pathlib import Path

from . import helper


DATA_DIR = Path("/data")
USERS_PATH = DATA_DIR / "users.json"
SETTINGS_PATH = DATA_DIR / "settings.json"


MITA_CONFIG_PATH = DATA_DIR / "mita-server.json"


USERNAME_RE = re.compile(r"^[A-Za-z0-9_.-]{1,64}$")
HWID_RE = re.compile(r"^[A-Za-z0-9=-]{10,64}$")
DEVICE_ID_RE = re.compile(r"^[A-Fa-f0-9]{16}$")
PASSWORD_MAX_LENGTH = 256
# Placeholder shipped in config.yaml. It is public, so it must never become a live credential.
PLACEHOLDER_PASSWORD = "change-this-password"


class StateError(RuntimeError):
    """Persisted state is unreadable; mutations must stop until it is restored."""


class TransactionLock:
    """Reentrant Python adapter to the same directory flock used by Go.

    The lease covers the entire read/modify/write/reload sequence, not merely
    individual helper calls. No lock file is added to backup/restore volumes.
    """
    def __init__(self):
        self._threads = threading.RLock()
        self._local = threading.local()

    def acquire(self, blocking=True):
        if not self._threads.acquire(blocking=blocking):
            return False
        depth = getattr(self._local, "depth", 0)
        if depth:
            self._local.depth = depth + 1
            return True
        descriptor = None
        try:
            DATA_DIR.mkdir(parents=True, exist_ok=True)
            descriptor = os.open(DATA_DIR, os.O_RDONLY | os.O_DIRECTORY)
            mode = fcntl.LOCK_EX | (0 if blocking else fcntl.LOCK_NB)
            fcntl.flock(descriptor, mode)
            self._local.descriptor = descriptor
            self._local.depth = 1
            return True
        except BlockingIOError:
            if descriptor is not None:
                os.close(descriptor)
            self._threads.release()
            if not blocking:
                return False
            raise
        except BaseException:
            if descriptor is not None:
                os.close(descriptor)
            self._threads.release()
            raise

    def release(self):
        depth = getattr(self._local, "depth", 0)
        if not depth:
            raise RuntimeError("transaction lock is not held")
        try:
            if depth == 1:
                os.close(self._local.descriptor)
                del self._local.descriptor
        finally:
            self._local.depth = depth - 1
            self._threads.release()

    @property
    def descriptor(self):
        return self._local.descriptor

    def __enter__(self):
        self.acquire()
        return self

    def __exit__(self, *_):
        self.release()


LOCK = TransactionLock()


def load_json(path, default, strict=False):
    """Read JSON state. With strict=True a corrupt file raises instead of acting empty."""
    try:
        return helper.run("storage-read", {"path": str(path), "default": default, "strict": strict})
    except ValueError as exc:
        raise StateError(str(exc)) from exc


def write_json(path, value):
    try:
        helper.run("storage-write", {"path": str(path), "value": value})
    except ValueError as exc:
        raise OSError(str(exc)) from exc


def utc_now():
    return datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")


@contextlib.contextmanager
def data_directory_lock():
    if not LOCK.acquire(blocking=False):
        raise StateError("another process is preparing the data directory")
    try:
        yield LOCK.descriptor
    finally:
        LOCK.release()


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
