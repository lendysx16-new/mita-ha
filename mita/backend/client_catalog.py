"""The catalog of client apps shown on the subscription page and their GitHub downloads."""
import json
import re
import threading
import time
from pathlib import Path

from . import helper


RELEASE_CACHE_LOCK = threading.RLock()
RELEASE_CACHE = {}
RELEASE_CACHE_TTL = 900


CLIENT_CATALOG_PATH = Path(__file__).resolve().parent.parent / "clients.json"


def load_client_catalog(path=None):
    """Read the subscription client catalog shared with subscription.html and tests."""
    with (path or CLIENT_CATALOG_PATH).open("r", encoding="utf-8") as f:
        clients = json.load(f)["clients"]
    for client in clients:
        for download in client["downloads"]:
            if ("asset" in download) == ("url" in download):
                raise ValueError(f"{client['id']}: download needs exactly one of asset/url")
            if "asset" in download:
                re.compile(download["asset"])
                if not client.get("repo") or not download.get("target"):
                    raise ValueError(f"{client['id']}: GitHub download needs repo and target")
    return clients


CLIENTS = load_client_catalog()
# Allowlist for /sub/<token>/download/<client>/<target>: only these release assets are resolved.
GITHUB_DOWNLOADS = {
    client["id"]: {
        "repo": client["repo"],
        "targets": {d["target"]: d["asset"] for d in client["downloads"] if "asset" in d},
    }
    for client in CLIENTS
    if client.get("repo")
}


def public_client_catalog():
    """Catalog for the browser: no regexes or repository internals."""
    return helper.run("catalog-public", {"clients": CLIENTS})


def resolve_github_download(client_id, target_id):
    client = GITHUB_DOWNLOADS.get(client_id)
    if not client:
        raise ValueError("unknown client")
    pattern = client["targets"].get(target_id)
    if not pattern:
        raise ValueError("unknown download target")

    repo = client["repo"]
    now = time.monotonic()
    with RELEASE_CACHE_LOCK:
        cached = RELEASE_CACHE.get(repo)
        if cached and now - cached["time"] < RELEASE_CACHE_TTL:
            assets = cached["assets"]
        else:
            try:
                entries = helper.run("catalog-release", {"repo": repo})
            except (OSError, ValueError) as exc:
                raise RuntimeError(str(exc)) from exc
            # Keep the existing first-seen asset ordering and cache lifetime.
            assets = {entry["name"]: entry["browser_download_url"] for entry in entries}
            RELEASE_CACHE[repo] = {"time": now, "assets": assets}

    try:
        return helper.run("catalog-match", {"pattern": pattern, "assets": [
            {"name": name, "browser_download_url": url} for name, url in assets.items()
        ]})
    except (OSError, ValueError) as exc:
        raise RuntimeError(str(exc)) from exc
