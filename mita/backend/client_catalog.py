"""The catalog of client apps shown on the subscription page and their GitHub downloads."""
import json
import re
from pathlib import Path

from . import helper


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

    # Production download requests are handled by the long-running Go HTTP
    # server, which owns the 15-minute release cache. This compatibility
    # function is kept for callers of the private Python handler and tests.
    try:
        return helper.run("catalog-match", {"pattern": pattern, "assets":
                          helper.run("catalog-release", {"repo": client["repo"]})})
    except (OSError, ValueError) as exc:
        raise RuntimeError(str(exc)) from exc
