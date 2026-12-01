"""The admin panel HTTP API."""
import base64
import copy
import hashlib
import hmac
import ipaddress
import os
import re
import secrets
import subprocess
import time
import urllib.error
import urllib.parse
import urllib.request
from http import HTTPStatus

from . import backups, geo, http_base, hysteria, log_forwarder, mita_server, notify, outbound_health, outbound_subscriptions, outbounds, routing, storage, subscription_feed, traffic_stats, validation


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
    settings["outbounds"] = [public_outbound(entry) for entry in outbounds.outbound_entries(settings)]
    settings["routing_final"] = settings.get("routing_final") or "direct"

    def count(value):
        return len(value) if isinstance(value, list) else int(value or 0)
    settings["geo_snapshots"] = {
        url: {"domains": count(snap.get("domains")), "ip_ranges": count(snap.get("ip_ranges")),
              "updated_at": snap.get("updated_at"), "source": snap.get("source", "json")}
        for url, snap in settings.get("geo_snapshots", {}).items()
    }
    return settings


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
        raise http_base.ApiError(HTTPStatus.NOT_FOUND, "user not found")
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


class AdminHandler(http_base.CommonHandler):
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
                                (http_base.WEB_DIR / "login.html").read_bytes(), headers=ADMIN_PAGE_HEADERS)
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
                                (http_base.WEB_DIR / "login.html").read_bytes(), headers=ADMIN_PAGE_HEADERS)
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
        except http_base.ApiError as exc:
            self.send_json(exc.status, {"error": exc.message})
        except ValueError as exc:
            self.send_json(HTTPStatus.BAD_REQUEST, {"error": str(exc)})
        except (mita_server.MitaReloadError, storage.StateError) as exc:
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
        page = (http_base.WEB_DIR / "admin.html").read_bytes()
        self.send_bytes(HTTPStatus.OK, "text/html; charset=utf-8", page, headers=ADMIN_PAGE_HEADERS)

    def route_asset(self, asset):
        data = (http_base.WEB_DIR / "assets" / asset).read_bytes()
        self.send_bytes(HTTPStatus.OK, "text/javascript; charset=utf-8", data,
                        headers={"X-Content-Type-Options": "nosniff"})

    def route_get_state(self):
        settings = storage.get_settings()
        return HTTPStatus.OK, {
            "users": [subscription_feed.public_user(u) for u in storage.get_users()],
            "settings": admin_settings(settings),
            "outbound_enabled": True,
            "sing_box_available": outbounds.sing_box_available(),
            "sing_box_running": outbounds.sing_box_available() and routing.SING_BOX.running(),
            "outbound_health": dict(outbound_health.OUTBOUND_HEALTH),
            "restart_pending": routing.restart_pending(settings),
            "geo_dat": geo.geo_dat_status(),
            "routing_active": routing.routing_active(settings),
            "sing_box_route": (routing.sing_box_config_or_none(settings) or {}).get("route"),
            "hysteria2": hysteria.hysteria2_status(),
        }

    def route_get_traffic(self):
        try:
            return HTTPStatus.OK, {"users": traffic_stats.get_traffic_view()}
        except (RuntimeError, subprocess.SubprocessError, OSError) as exc:
            raise http_base.ApiError(HTTPStatus.SERVICE_UNAVAILABLE, str(exc)) from exc

    def route_get_user_traffic(self, username):
        user = find_user(storage.get_users(), username)
        try:
            return HTTPStatus.OK, {"buckets": traffic_stats.get_traffic_history(traffic_stats.user_traffic_accounts(user))}
        except (RuntimeError, subprocess.SubprocessError, OSError) as exc:
            raise http_base.ApiError(HTTPStatus.SERVICE_UNAVAILABLE, "Daily traffic is unavailable. Try again.") from exc

    def route_get_device_traffic(self, username, device_id):
        user = find_user(storage.get_users(), username)
        account = next((device.get("mita_username") for device in user.get("devices", [])
                        if device.get("id") == device_id), None)
        if not account:
            raise http_base.ApiError(HTTPStatus.NOT_FOUND, "device not found")
        try:
            return HTTPStatus.OK, {"buckets": traffic_stats.get_traffic_history([account])}
        except (RuntimeError, subprocess.SubprocessError, OSError) as exc:
            raise http_base.ApiError(HTTPStatus.SERVICE_UNAVAILABLE, "Daily traffic is unavailable. Try again.") from exc

    def route_get_log_db(self):
        return HTTPStatus.OK, {"status": log_forwarder.get_log_db_status()}

    def route_get_backup(self):
        return HTTPStatus.OK, {"status": backups.get_backup_status()}

    def route_get_notifications(self):
        return HTTPStatus.OK, notify.public_telegram_settings(notify.telegram_settings())

    def route_update_notifications(self):
        body = self.read_json()
        with storage.LOCK:
            saved = notify.notification_settings()
            settings = notify.telegram_settings(saved)
            settings["enabled"] = validation.parse_bool(body, "enabled", settings["enabled"])
            for key in ("bot_token", "outbound"):
                if key in body:
                    if not isinstance(body[key], str):
                        raise ValueError(f"{key} must be a string")
                    settings[key] = body[key].strip()
            if "chat_ids" in body:
                if not isinstance(body["chat_ids"], list):
                    raise ValueError("chat_ids must be an array")
                settings["chat_ids"] = notify.normalize_telegram_chat_ids(body["chat_ids"])
            elif "chat_id" in body:
                if not isinstance(body["chat_id"], str):
                    raise ValueError("chat_id must be a string")
                settings["chat_ids"] = notify.normalize_telegram_chat_ids(body["chat_id"])
            if "outbound" in body and settings["outbound"] and not any(
                entry["name"] == settings["outbound"] for entry in outbounds.outbound_entries(storage.get_settings())
            ):
                raise ValueError("select an existing outbound for Telegram")
            notify.validate_telegram_settings(settings)
            storage.write_json(notify.NOTIFICATIONS_PATH, {**{key: value for key, value in saved.items() if key != "chat_id"}, **settings})
        return HTTPStatus.OK, notify.public_telegram_settings(settings)

    def route_test_notification(self):
        self.read_json()
        try:
            notify.send_telegram_message(notify.telegram_settings(), "Mita: Telegram test notification.")
        except OSError as exc:
            raise http_base.ApiError(HTTPStatus.BAD_GATEWAY, str(exc)) from None
        return HTTPStatus.OK, {"sent": True}

    def route_get_smtp_notifications(self):
        return HTTPStatus.OK, notify.public_smtp_settings(notify.smtp_settings())

    def route_update_smtp_notifications(self):
        body = self.read_json()
        with storage.LOCK:
            saved = notify.notification_settings()
            settings = notify.smtp_settings(saved)
            settings["enabled"] = validation.parse_bool(body, "enabled", settings["enabled"])
            settings["port"] = validation.parse_int(body, "port", settings["port"], 1, 65535)
            for key in ("host", "security", "username", "password", "sender", "recipient"):
                if key in body:
                    value = body[key]
                    if not isinstance(value, str) or len(value) > 1024 or any(c in value for c in "\r\n\x00"):
                        raise ValueError(f"invalid SMTP {key}")
                    settings[key] = value if key == "password" else value.strip()
            if "username" in body and not settings["username"] and "password" not in body:
                settings["password"] = ""
            notify.validate_smtp_settings(settings)
            storage.write_json(notify.NOTIFICATIONS_PATH, {**saved, "smtp": settings})
        return HTTPStatus.OK, notify.public_smtp_settings(settings)

    def route_test_smtp_notification(self):
        self.read_json()
        try:
            notify.send_smtp_message(notify.smtp_settings(), "Mita: SMTP test notification.")
        except OSError as exc:
            raise http_base.ApiError(HTTPStatus.BAD_GATEWAY, str(exc)) from None
        return HTTPStatus.OK, {"sent": True}

    # ----- users -----
    def route_create_user(self):
        body = self.read_json()
        username = body.get("username", "")
        username = username.strip() if isinstance(username, str) else ""
        if not storage.USERNAME_RE.fullmatch(username):
            raise ValueError("username must contain only A-Z, a-z, 0-9, _, . or -")
        password, generated = validation.parse_password(body)
        with storage.LOCK:
            settings = storage.get_settings()
            users = storage.get_users()
            if any(u["username"] == username for u in users):
                raise ValueError("user already exists")
            previous = copy.deepcopy(users)
            user = {
                "username": username,
                "password": password,
                "allow_private_ip": validation.parse_bool(body, "allow_private_ip", bool(settings.get("default_allow_private_ip", False))),
                "allow_loopback_ip": validation.parse_bool(body, "allow_loopback_ip", bool(settings.get("default_allow_loopback_ip", False))),
                "token": secrets.token_urlsafe(24),
                "legacy_enabled": validation.parse_bool(body, "legacy_enabled", True),
                "device_limit": 0,
                "devices": [],
            }
            users.append(user)
            reload_output = mita_server.persist_and_reload(storage.USERS_PATH, users, previous)
            result = subscription_feed.public_user(user)
        return HTTPStatus.CREATED, {
            "user": result,
            "generated_password": generated or None,
            "mita_reloaded": True,
            "mita_output": reload_output,
        }

    def route_rotate_token(self, username):
        with storage.LOCK:
            users = storage.get_users()
            user = find_user(users, username)
            user["token"] = secrets.token_urlsafe(24)
            storage.write_json(storage.USERS_PATH, users)  # Tokens are not part of the mita config.
            result = subscription_feed.public_user(user)
        return HTTPStatus.OK, {"user": result}

    def route_reset_password(self, username):
        body = self.read_json()
        password, generated = validation.parse_password(body)
        with storage.LOCK:
            users = storage.get_users()
            user = find_user(users, username)
            previous = copy.deepcopy(users)
            user["password"] = password
            if user.get("legacy_enabled", True):
                mita_server.persist_and_reload(storage.USERS_PATH, users, previous)
            else:  # Password is only used by the legacy credential.
                storage.write_json(storage.USERS_PATH, users)
            result = subscription_feed.public_user(user)
        return HTTPStatus.OK, {"user": result, "generated_password": generated or None}

    def route_update_user(self, username):
        body = self.read_json()
        with storage.LOCK:
            users = storage.get_users()
            user = find_user(users, username)
            previous = copy.deepcopy(users)
            before = {k: bool(user.get(k, d)) for k, d in
                      (("allow_private_ip", False), ("allow_loopback_ip", False), ("legacy_enabled", True))}
            after = {k: validation.parse_bool(body, k, v) for k, v in before.items()}
            limit = validation.parse_int(body, "device_limit", int(user.get("device_limit", 0) or 0), 0, 100)
            if limit > 0 and len(user.get("devices", [])) > limit:
                raise ValueError("device_limit is lower than the number of registered devices")
            if "proxy_outbound" in body:
                raise ValueError("per-user outbound assignment is no longer supported")
            user.update(after)
            user["device_limit"] = limit
            if after != before:
                mita_server.persist_and_reload(storage.USERS_PATH, users, previous)
            else:
                storage.write_json(storage.USERS_PATH, users)
            result = subscription_feed.public_user(user)
        return HTTPStatus.OK, {"user": result}

    def route_delete_device(self, username, device_id):
        with storage.LOCK:
            users = storage.get_users()
            user = find_user(users, username)
            devices = user.get("devices", [])
            if not any(d.get("id") == device_id for d in devices):
                raise http_base.ApiError(HTTPStatus.NOT_FOUND, "device not found")
            if not user.get("legacy_enabled", True) and len(devices) == 1:
                raise ValueError("enable legacy access before removing the last device")
            previous = copy.deepcopy(users)
            user["devices"] = [d for d in devices if d.get("id") != device_id]
            mita_server.persist_and_reload(storage.USERS_PATH, users, previous)
            result = subscription_feed.public_user(user)
        return HTTPStatus.OK, {"deleted": device_id, "user": result}

    def route_delete_user(self, username):
        with storage.LOCK:
            users = storage.get_users()
            find_user(users, username)
            new_users = [u for u in users if u["username"] != username]
            if not new_users:
                raise ValueError("at least one user must remain")
            reload_output = mita_server.persist_and_reload(storage.USERS_PATH, new_users, users)
        return HTTPStatus.OK, {"deleted": username, "mita_reloaded": True, "mita_output": reload_output}

    # ----- settings -----
    def route_restart_mita(self):
        try:
            output = routing.restart_mita()
        except (mita_server.MitaReloadError, ValueError, OSError, subprocess.TimeoutExpired) as exc:
            raise http_base.ApiError(HTTPStatus.SERVICE_UNAVAILABLE, f"Mita restart failed: {exc}") from exc
        return HTTPStatus.OK, {"restarted": True, "mita_output": output}

    def require_sing_box(self):
        if not outbounds.sing_box_available():
            raise http_base.ApiError(HTTPStatus.NOT_FOUND, "outbounds are only available in the Linux image")

    def outbound_from_body(self):
        body = self.read_json(max_bytes=outbounds.OUTBOUND_MAX_BYTES * 3)
        outbound, suggested = outbounds.parse_outbound_config(body.get("config"))
        return body, outbound, suggested

    def apply_outbounds(self, settings, previous_settings):
        routing.managed_egress(settings)
        routing.apply_routing(settings, previous_settings)

    def saved_subscription_entry(self, name):
        with storage.LOCK:
            entry = next((e for e in outbounds.outbound_entries(storage.get_settings()) if e["name"] == name), None)
        if entry is None or not entry.get("subscription"):
            raise http_base.ApiError(HTTPStatus.NOT_FOUND, "saved subscription not found")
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
        headers = outbound_subscriptions.parse_subscription_headers(body.get("headers", ""))
        result = outbound_subscriptions.parse_subscription_servers(
            outbound_subscriptions.fetch_outbound_subscription(url.strip() if isinstance(url, str) else url, headers)
        )
        if binding:
            try:
                config = outbound_subscriptions.selected_subscription_config(result, binding, entry["outbound"])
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
        if not outbound_health.PREVIEW_PROBE_LOCK.acquire(blocking=False):
            raise http_base.ApiError(HTTPStatus.SERVICE_UNAVAILABLE, "another unsaved server is being tested")
        try:
            return HTTPStatus.OK, {"health": outbound_health.probe_unsaved_outbound(outbound)}
        finally:
            outbound_health.PREVIEW_PROBE_LOCK.release()

    def route_add_outbound(self):
        self.require_sing_box()
        body, outbound, suggested = self.outbound_from_body()
        name = body.get("name") or suggested
        if not outbounds.valid_outbound_name(name.strip() if isinstance(name, str) else name):
            raise ValueError("enter a name of up to 64 printable characters")
        name = name.strip()
        with storage.LOCK:
            settings = storage.get_settings()
            previous_settings = copy.deepcopy(settings)
            previous = outbounds.outbound_entries(settings)
            if len(previous) >= outbounds.SING_BOX_MAX_OUTBOUNDS:
                raise ValueError(f"at most {outbounds.SING_BOX_MAX_OUTBOUNDS} outbounds are supported")
            if name in {entry["name"] for entry in previous} or name == routing.ROUTER_NAME:
                raise ValueError(f"an outbound named {name!r} already exists")
            entry = {"name": name, "outbound": outbound, "port": outbounds.allocate_outbound_port(previous),
                     "password": secrets.token_urlsafe(24)}
            if body.get("subscription") is not None:
                entry["subscription"] = outbound_subscriptions.subscription_binding(body["subscription"])
            settings["outbounds"] = previous + [entry]
            self.apply_outbounds(settings, previous_settings)
            pending = routing.restart_pending(settings)
        # Policies can use it immediately once sing-box has applied its config.
        return HTTPStatus.CREATED, {"outbound": public_outbound(entry), "restart_required": pending,
                                    "health": outbound_health.check_outbound(name)}

    def route_update_outbound(self, name):
        self.require_sing_box()
        body, outbound, _ = self.outbound_from_body()
        with storage.LOCK:
            settings = storage.get_settings()
            previous_settings = copy.deepcopy(settings)
            previous = outbounds.outbound_entries(settings)
            entry = next((e for e in previous if e["name"] == name), None)
            if entry is None:
                raise http_base.ApiError(HTTPStatus.NOT_FOUND, "outbound not found")
            same_config = entry["outbound"] == outbound
            entry = dict(entry, outbound=outbound)
            selection = body.get("subscription")
            if isinstance(selection, dict) and selection.get("stored") is True:
                binding = entry.get("subscription")
                if not binding:
                    raise http_base.ApiError(HTTPStatus.NOT_FOUND, "saved subscription not found")
                options = {key: selection[key] for key in ("selector", "server_name", "refresh") if key in selection}
                updated = outbound_subscriptions.subscription_binding({**binding, **options})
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
                entry["subscription"] = outbound_subscriptions.subscription_binding(selection)
            elif "subscription" in body or not same_config:
                entry.pop("subscription", None)
            settings["outbounds"] = [entry if e["name"] == name else e for e in previous]
            self.apply_outbounds(settings, previous_settings)
        # Same local port and credentials: only sing-box restarts, Mita keeps running.
        return HTTPStatus.OK, {"outbound": public_outbound(entry), "restart_required": False,
                               "health": outbound_health.check_outbound(name)}

    def route_test_outbound(self, name):
        self.require_sing_box()
        result = outbound_health.check_outbound(name)
        if result is None:
            raise http_base.ApiError(HTTPStatus.NOT_FOUND, "outbound not found")
        return HTTPStatus.OK, {"health": result}

    def route_delete_outbound(self, name):
        self.require_sing_box()
        with storage.LOCK:
            settings = storage.get_settings()
            previous_settings = copy.deepcopy(settings)
            previous = outbounds.outbound_entries(settings)
            if not any(e["name"] == name for e in previous):
                raise http_base.ApiError(HTTPStatus.NOT_FOUND, "outbound not found")
            settings["outbounds"] = [e for e in previous if e["name"] != name]
            self.apply_outbounds(settings, previous_settings)
            pending = routing.restart_pending(settings)
        outbound_health.OUTBOUND_HEALTH.pop(name, None)
        return HTTPStatus.OK, {"deleted": name, "restart_required": pending}

    def route_update_settings(self):
        body = self.read_json(max_bytes=4 * 1024 * 1024)  # domain lists can be large
        downloaded = {}
        if "egress" in body or "geo_sources" in body:
            # Download lists that are new or whose source changed before taking the lock;
            # a large geosite.dat can take a while.
            current = storage.get_settings()
            sources = geo.normalize_geo_sources(body["geo_sources"]) if "geo_sources" in body \
                else current.get("geo_sources") or {}
            if "egress" in body:
                rules = (body["egress"].get("rules") if isinstance(body["egress"], dict) else None) or []
                items = geo.policy_geo_urls({"egress": {"rules": [
                    dict(rule, geoUrls=geo.normalize_geo_urls(rule["geoUrls"]))
                    for rule in rules if isinstance(rule, dict) and "geoUrls" in rule
                ]}})
            else:
                items = geo.policy_geo_urls(current)
            for item in geo.stale_geo_snapshots(items, current.get("geo_snapshots", {}), sources):
                downloaded[item] = geo.download_geo_snapshot(item, sources)
        with storage.LOCK:
            settings = storage.get_settings()
            previous = copy.deepcopy(settings)
            host = body.get("public_mieru_host", settings.get("public_mieru_host", ""))
            host = host.strip() if isinstance(host, str) else ""
            if not host or "/" in host or any(c.isspace() for c in host) or len(host) > 253:
                raise ValueError("invalid public_mieru_host")
            port = validation.parse_int(body, "public_mieru_port", int(settings.get("public_mieru_port", 8443)), 1, 65535)
            base = mita_server.normalize_base_url(body.get("subscription_base_url", settings.get("subscription_base_url", "")))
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
                settings["contact_email"] = mita_server.normalize_contact_email(body["contact_email"])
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
                settings["hysteria2_port"] = validation.parse_int(body, "hysteria2_port", 443, 1, 65535)
            if "postgres_outbound" in body:
                via = body["postgres_outbound"] or ""
                if not isinstance(via, str):
                    raise ValueError("postgres_outbound must be an outbound name or empty")
                settings["postgres_outbound"] = via

            if "geo_sources" in body:
                settings["geo_sources"] = geo.normalize_geo_sources(body["geo_sources"])
                snapshots = {**settings.get("geo_snapshots", {}), **downloaded}
                if geo.stale_geo_snapshots(geo.policy_geo_urls(settings), snapshots, settings["geo_sources"]):
                    raise ValueError("a Geo list changed while saving; save again")
                settings["geo_snapshots"] = snapshots
            if "egress" in body:
                settings["egress"] = routing.normalize_egress(
                    body["egress"], extra_proxy_names=routing.egress_extra_proxy_names(settings))
                used = set(geo.policy_geo_urls(settings))
                snapshots = {**settings.get("geo_snapshots", {}), **downloaded}
                if geo.stale_geo_snapshots(used, snapshots, settings.get("geo_sources") or {}):
                    raise ValueError("a Geo list changed while saving; save again")
                settings["geo_snapshots"] = {url: snap for url, snap in snapshots.items() if url in used}
            if "routing_final" in body:
                settings["routing_final"] = routing.normalize_routing_final(body["routing_final"], settings)
            routing_changed = any(
                key in body for key in ("egress", "geo_sources", "routing_final", "postgres_outbound")) or (
                "postgres_dsn" in body and bool(settings.get("postgres_outbound")))
            if routing_changed:
                routing.managed_egress(settings)

            settings["public_mieru_host"] = host
            settings["public_mieru_port"] = port
            settings["subscription_base_url"] = base
            reload_output = ""
            if routing_changed:
                # Policies live in sing-box: restart it with the new rules (Mita keeps running).
                routing.apply_routing(settings, previous)
            if settings.get("log_level", "INFO") != old_log_level:
                try:
                    reload_output = mita_server.persist_and_reload(storage.SETTINGS_PATH, settings, previous)
                except mita_server.MitaReloadError:
                    if routing_changed:  # settings were restored; bring sing-box back as well
                        try:
                            routing.apply_routing(previous, settings)
                        except (ValueError, OSError) as exc:
                            print(f"[web] could not restore the previous awgm-box routing: {exc}", flush=True)
                    raise
            elif not routing_changed:
                storage.write_json(storage.SETTINGS_PATH, settings)
            if routing_changed:
                geo.prune_geo_rule_sets(settings)
            pending = routing.restart_pending(settings)

        return HTTPStatus.OK, {
            "settings": admin_settings(settings),
            "restart_required": pending,
            "mita_reloaded": settings.get("log_level", "INFO") != old_log_level,
            "mita_output": reload_output,
        }
