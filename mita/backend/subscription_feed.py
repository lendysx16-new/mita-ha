"""Client subscriptions: the Clash profile, the public page and HWID devices."""
import copy
import json
import secrets
from http import HTTPStatus
from pathlib import Path

from . import client_catalog, helper, mita_server, storage


SUBSCRIPTION_PAGE_PATH = Path("/app/subscription.html")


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


def subscription_yaml(user, credential=None):
    settings = storage.get_settings()
    profile_settings = {
        "public_mieru_host": settings["public_mieru_host"],
        "public_mieru_port": int(settings["public_mieru_port"]),
        "hysteria2_enabled": bool(settings.get("hysteria2_enabled")),
        "hysteria2_host": settings.get("hysteria2_host") or "",
        "hysteria2_sni": settings.get("hysteria2_sni") or "",
    }
    if profile_settings["hysteria2_enabled"]:
        profile_settings["hysteria2_port"] = int(settings.get("hysteria2_port", 443))
    return helper.run("subscription-yaml", {
        "user": {"username": user["username"], "password": user["password"]},
        "credential": credential or None, "settings": profile_settings,
    })


def find_user_by_token(token):
    return next(
        (
            user
            for user in storage.get_users()
            if secrets.compare_digest(str(user.get("token", "")), token)
        ),
        None,
    )


def detect_platform_from_user_agent(user_agent):
    return helper.run("subscription-platform", {"agent": str(user_agent or "")})


def render_subscription_page(user, request_headers=None):
    template = SUBSCRIPTION_PAGE_PATH.read_text(encoding="utf-8")
    settings = storage.get_settings()
    return helper.run("subscription-html", {
        "template": template,
        "user": {"username": user["username"], "token": user["token"],
                 "legacy_enabled": bool(user.get("legacy_enabled", True))},
        "settings": {"subscription_base_url": settings.get("subscription_base_url", ""),
                     "contact_email": settings.get("contact_email", "")},
        "agent": str(request_headers.get("User-Agent", "") or "") if request_headers is not None else "",
        "clients": client_catalog.public_client_catalog(),
    })


def subscription_page_headers(page):
    return helper.run("subscription-headers", {"page": page})


def public_device(device):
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
    }


def public_user(user):
    base = storage.get_settings().get("subscription_base_url", "").rstrip("/")
    return {
        "username": user["username"],
        "allow_private_ip": bool(user.get("allow_private_ip", False)),
        "allow_loopback_ip": bool(user.get("allow_loopback_ip", False)),
        "subscription_url": base + "/sub/" + user["token"],
        "legacy_enabled": bool(user.get("legacy_enabled", True)),
        "default_password": user.get("password") == storage.PLACEHOLDER_PASSWORD,
        "device_limit": int(user.get("device_limit", 0) or 0),
        "devices": [public_device(d) for d in user.get("devices", [])],
    }


def _header(headers, name, max_len=256):
    return str(headers.get(name, "") or "").strip()[:max_len]


def resolve_subscription(token, headers):
    response_headers = {"x-hwid-active": "true"}
    with storage.LOCK:
        users = storage.get_users()
        # The Go plan needs only identity/limit metadata, never user passwords.
        identities = [{
            "token": str(user.get("token", "")),
            "legacy_enabled": bool(user.get("legacy_enabled", True)),
            "device_limit": int(user.get("device_limit", 0) or 0),
            "devices": [{"hwid": str(d.get("hwid", ""))} for d in user.get("devices", [])],
        } for user in users]
        plan = helper.run("hwid-plan", {
            "token": token,
            "users": identities,
            "headers": {name: _header(headers, name, limit) for name, limit in (
                ("x-hwid", 128), ("x-device-os", 80), ("x-ver-os", 80),
                ("x-device-model", 120), ("user-agent", 200),
            )},
        })
        kind = plan["kind"]
        if kind == "not-found":
            return None, None, {}, HTTPStatus.NOT_FOUND, "subscription not found"
        user = users[plan["user_index"]]
        if kind == "legacy":
            credential = {"username": user["username"], "password": user["password"],
                          "label": user["username"]}
            return user, credential, response_headers, None, None
        if kind == "required":
            response_headers["x-hwid-not-supported"] = "true"
            return None, None, response_headers, HTTPStatus.NOT_FOUND, "HWID is required for this subscription"
        if kind == "limit":
            response_headers["x-hwid-max-devices-reached"] = "true"
            response_headers["x-hwid-limit"] = "true"
            return None, None, response_headers, HTTPStatus.NOT_FOUND, "device limit reached"
        devices = user.setdefault("devices", [])
        if kind == "existing":
            device = devices[plan["device_index"]]
            for key, value in plan["metadata"].items():
                if value:
                    device[key] = value
            device["last_seen"] = plan["last_seen"]
            storage.write_json(storage.USERS_PATH, users)
        elif kind == "new":
            previous = copy.deepcopy(users)
            device = plan["device"]
            devices.append(device)
            try:
                mita_server.persist_and_reload(storage.USERS_PATH, users, previous)
            except mita_server.MitaReloadError as exc:
                return None, None, response_headers, HTTPStatus.SERVICE_UNAVAILABLE, str(exc)
        else:
            raise RuntimeError("invalid HWID plan")
        credential = {"username": device["mita_username"], "password": device["password"],
                      "label": device_display_name(device)}
        return user, credential, response_headers, None, None
