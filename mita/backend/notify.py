"""Telegram and SMTP notification channels."""
import contextlib
import ipaddress
import json
import os
import re
import smtplib
import ssl
from email.errors import MessageError
from email.headerregistry import Address
from email.message import EmailMessage
from http.client import HTTPException, HTTPSConnection

from . import outbound_health, outbounds, storage


NOTIFICATIONS_PATH = storage.DATA_DIR / "notifications.json"


def notification_settings():
    settings = storage.load_json(NOTIFICATIONS_PATH, {}, strict=True)
    if not isinstance(settings, dict):
        raise storage.StateError("notifications.json has an invalid structure")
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
        raw = outbound_health.connect_outbound(self.entry, self.host, self.port, self.timeout)
        try:
            self.sock = self._context.wrap_socket(raw, server_hostname=self.host)
        except Exception:
            raw.close()
            raise


def send_telegram_message(settings, message):
    validate_telegram_settings(settings, require_credentials=True)
    via = settings.get("outbound")
    if via:
        entry = next((e for e in outbounds.outbound_entries(storage.get_settings()) if e["name"] == via), None)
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
        raise storage.StateError("notifications.json has invalid SMTP settings")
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
