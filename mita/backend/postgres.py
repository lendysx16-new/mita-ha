"""PostgreSQL connections, optionally routed through an outbound."""
import re
import urllib.error
import urllib.parse
import urllib.request

try:
    import psycopg2
except ImportError:
    psycopg2 = None

from . import routing, storage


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
    via = "" if direct else (storage.get_settings().get("postgres_outbound") or "")
    if not via:
        return psycopg2.connect(dsn, **PG_CONNECT_OPTIONS)
    if not routing.SING_BOX.running():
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
