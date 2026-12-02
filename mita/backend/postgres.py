import re
import urllib.error
import urllib.parse
import urllib.request

try:
    import psycopg2
except ImportError:
    psycopg2 = None

from . import helper, routing, storage


PG_CONNECT_OPTIONS = {
    "connect_timeout": 8,
    "keepalives": 1, "keepalives_idle": 30, "keepalives_interval": 10, "keepalives_count": 3,
    "tcp_user_timeout": 60000,
}


PG_FORWARD_PORT = 1179


class PgRouteError(Exception):
    pass


def parse_pg_dsn(dsn):
    return helper.run("postgres-parse-dsn", {"dsn": dsn})


def pg_forward_target(dsn):
    return tuple(helper.run("postgres-forward-target", {"dsn": dsn or ""}))


def pg_connect(dsn, direct=False):
    via = "" if direct else (storage.get_settings().get("postgres_outbound") or "")
    if not via:
        return psycopg2.connect(dsn, **PG_CONNECT_OPTIONS)
    if not routing.SING_BOX.running():
        raise PgRouteError(f"awgm-box is not running, so the PostgreSQL connection through {via!r} is unavailable")
    return psycopg2.connect(dsn, hostaddr="127.0.0.1", port=PG_FORWARD_PORT, **PG_CONNECT_OPTIONS)


def db_error_text(exc, dsn):
    if isinstance(exc, PgRouteError):
        return str(exc)
    driver_error = getattr(psycopg2, "Error", None)
    if not (isinstance(driver_error, type) and isinstance(exc, driver_error)):
        return type(exc).__name__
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
