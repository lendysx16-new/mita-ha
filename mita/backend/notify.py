"""Telegram and SMTP notification channels."""
import os

from . import helper, outbounds, storage


NOTIFICATIONS_PATH = storage.DATA_DIR / "notifications.json"


def notification_settings():
    settings = storage.load_json(NOTIFICATIONS_PATH, {}, strict=True)
    if not isinstance(settings, dict):
        raise storage.StateError("notifications.json has an invalid structure")
    return settings


def normalize_telegram_chat_ids(value):
    """Accept old single-ID settings and new JSON arrays without duplicate recipients."""
    return helper.run("telegram-normalize", {"chat_ids": value})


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
    helper.run("telegram-validate", {"settings": settings, "require": require_credentials})


def send_telegram_message(settings, message):
    payload = {"settings": settings, "message": message}
    via = settings.get("outbound")
    if via:
        entry = next((e for e in outbounds.outbound_entries(storage.get_settings()) if e["name"] == via), None)
        if entry is None:
            raise OSError("The Telegram outbound no longer exists. Select another in Notifications.")
        payload["outbound"] = {"port": entry["port"], "password": entry["password"]}
    helper.run("telegram-send", payload)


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
    helper.run("smtp-validate", {"settings": settings, "require": require_server})


def send_smtp_message(settings, message):
    helper.run("smtp-send", {"settings": settings, "message": message})
