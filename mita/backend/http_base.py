"""Shared HTTP server pieces: base handler, API errors and listening ports."""
import json
import re
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path


ADMIN_PORT = 8098
SUB_PORT = 8099


# The admin page and its modules. Compose bind-mounts mita/web from the checkout here, so a
# frontend-only deploy is a `git merge` without an image rebuild; both are read per request.
WEB_DIR = Path(__file__).resolve().parent.parent / "web"

class CommonHandler(BaseHTTPRequestHandler):
    server_version = "mita/1"

    def log_message(self, fmt, *args):
        # Subscription tokens are credentials; never persist them in HTTP logs.
        message = re.sub(r"(/sub/)[A-Za-z0-9_-]{16,}", r"\1[redacted]", fmt % args)
        print("[web] %s - %s" % (self.address_string(), message), flush=True)

    def send_bytes(self, status, content_type, data, headers=None):
        if isinstance(data, str):
            data = data.encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(data)))
        self.send_header("Cache-Control", "no-store")
        for name, value in (headers or {}).items():
            for item in (value if isinstance(value, (tuple, list)) else (value,)):
                self.send_header(name, str(item))
        self.end_headers()
        self.wfile.write(data)

    def send_json(self, status, value, headers=None):
        self.send_bytes(
            status,
            "application/json; charset=utf-8",
            json.dumps(value, ensure_ascii=False),
            headers=headers,
        )

    def send_not_found_page(self):
        self.send_bytes(HTTPStatus.NOT_FOUND, "text/html; charset=utf-8",
                        (WEB_DIR / "not-found.html").read_bytes(),
                        headers={"X-Content-Type-Options": "nosniff"})

    def read_json(self, max_bytes=65536):
        try:
            length = int(self.headers.get("Content-Length", "0"))
        except (TypeError, ValueError) as exc:
            raise ValueError("invalid Content-Length") from exc
        if length < 0 or length > max_bytes:
            raise ValueError("request size is invalid")
        raw = self.rfile.read(length) if length else b"{}"
        try:
            body = json.loads(raw.decode("utf-8"))
        except (UnicodeDecodeError, json.JSONDecodeError) as exc:
            raise ValueError("invalid JSON body") from exc
        if not isinstance(body, dict):
            raise ValueError("JSON body must be an object")
        return body


class ApiError(Exception):
    def __init__(self, status, message):
        super().__init__(message)
        self.status = status
        self.message = message


class Server(ThreadingHTTPServer):
    # The stdlib default backlog of 5 resets connections during short bursts.
    request_queue_size = 64
    daemon_threads = True
