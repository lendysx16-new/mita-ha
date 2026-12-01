"""Public HTTP endpoints: subscriptions and the Hysteria auth callback."""
import json
import re
import secrets
import urllib.error
import urllib.parse
import urllib.request
from http import HTTPStatus

from . import client_catalog, http_base, hysteria, storage, subscription_feed


class SubscriptionHandler(http_base.CommonHandler):
    def do_GET(self):
        try:
            self.handle_subscription()
        except storage.StateError as exc:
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
            if not subscription_feed.find_user_by_token(token):
                self.send_json(HTTPStatus.NOT_FOUND, {"error": "subscription not found"})
                return
            asset_path = http_base.WEB_DIR / "assets" / asset_name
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
            if not subscription_feed.find_user_by_token(token):
                self.send_json(HTTPStatus.NOT_FOUND, {"error": "subscription not found"})
                return
            try:
                location = client_catalog.resolve_github_download(client_id, target_id)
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
            user = subscription_feed.find_user_by_token(token)
            if not user:
                self.send_not_found_page()
                return
            try:
                page = subscription_feed.render_subscription_page(user, self.headers)
            except OSError as exc:
                self.send_json(HTTPStatus.INTERNAL_SERVER_ERROR, {"error": str(exc)})
                return
            self.send_bytes(HTTPStatus.OK, "text/html; charset=utf-8", page,
                            headers=subscription_feed.subscription_page_headers(page))
            return

        user, credential, response_headers, error_status, error_message = subscription_feed.resolve_subscription(
            token,
            self.headers,
        )
        if error_status is not None:
            self.send_json(error_status, {"error": error_message}, headers=response_headers)
            return

        self.send_bytes(
            HTTPStatus.OK,
            "text/yaml; charset=utf-8",
            subscription_feed.subscription_yaml(user, credential),
            headers=response_headers,
        )


class HysteriaAuthHandler(http_base.CommonHandler):
    """Local-only HTTP authentication endpoint. It never registers new HWIDs."""

    def log_message(self, format, *args):
        pass  # The URL contains a secret and must not appear in logs.

    def do_POST(self):
        expected = storage.get_settings().get("hysteria2_auth_secret", "")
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
            account_id = hysteria.hy2_authenticate(data.get("auth") if isinstance(data, dict) else None)
        except (ValueError, UnicodeDecodeError, storage.StateError) as exc:
            account_id = None
        self.send_json(HTTPStatus.OK, {"ok": bool(account_id), "id": account_id or ""},
                       headers={"Cache-Control": "no-store"})
