"""First-run state, migrations, and building and reloading the Mita server config."""
import os
import re
import secrets
import subprocess
import urllib.error
import urllib.parse
import urllib.request

from . import backups, geo, outbounds, routing, storage


def migrate_users():
    users = storage.get_users()
    changed = False
    for user in users:
        if "proxy_outbound" in user:
            user.pop("proxy_outbound")
            changed = True
        if "legacy_enabled" not in user:
            user["legacy_enabled"] = True
            changed = True
        if "device_limit" not in user:
            user["device_limit"] = 0
            changed = True
        if "devices" not in user or not isinstance(user.get("devices"), list):
            user["devices"] = []
            changed = True
        for device in user["devices"]:
            if "first_seen" not in device:
                device["first_seen"] = device.get("last_seen") or storage.utc_now()
                changed = True
            if "last_seen" not in device:
                device["last_seen"] = device["first_seen"]
                changed = True
    if changed:
        storage.write_json(storage.USERS_PATH, users)


def normalize_base_url(value):
    value = str(value or "").strip().rstrip("/")
    parsed = urllib.parse.urlsplit(value)
    if (
        parsed.scheme not in ("http", "https")
        or not parsed.hostname
        or parsed.username is not None
        or parsed.password is not None
        or parsed.query
        or parsed.fragment
        or any(character.isspace() for character in value)
    ):
        raise ValueError("subscription_base_url must be an http(s) URL without credentials, query or fragment")
    try:
        _ = parsed.port  # Reject malformed port values before persisting.
    except ValueError as exc:
        raise ValueError("invalid subscription_base_url port") from exc
    return value


def normalize_contact_email(value):
    """Validate the optional public contact address before saving or displaying it."""
    if not isinstance(value, str):
        raise ValueError("invalid contact_email")
    address = value.strip()
    if not address:
        return ""
    if len(address) > 254 or not storage.CONTACT_EMAIL_RE.fullmatch(address):
        raise ValueError("invalid contact_email")
    local, domain = address.rsplit("@", 1)
    if (
        len(local) > 64
        or local.startswith(".")
        or local.endswith(".")
        or ".." in local
        or len(domain) > 253
    ):
        raise ValueError("invalid contact_email")
    labels = domain.split(".")
    if len(labels) < 2 or any(
        not label or len(label) > 63 or label.startswith("-") or label.endswith("-")
        for label in labels
    ) or not labels[-1].isalpha() or len(labels[-1]) < 2:
        raise ValueError("invalid contact_email")
    return address


def initialize():
    with storage.data_directory_lock():
        if (storage.DATA_DIR / backups.RESTORE_MARKER).exists():
            raise storage.StateError("restore was interrupted; rerun the restore command before starting Mita")
        initialize_state()


def env_public_port():
    try:
        port = int(os.environ.get("MITA_PUBLIC_PORT", "2022"))
    except ValueError as exc:
        raise storage.StateError("MITA_PUBLIC_PORT must be an integer between 1 and 65535") from exc
    if not 1 <= port <= 65535:
        raise storage.StateError("MITA_PUBLIC_PORT must be an integer between 1 and 65535")
    return port


def mieru_listen_ports():
    ports = {}
    for value in os.environ.get("MITA_MIERU_LISTEN_PORTS", "2022").split(","):
        value = value.strip()
        if not re.fullmatch(r"[0-9]{1,5}", value) or not 1 <= int(value) <= 65535:
            raise storage.StateError("MITA_MIERU_LISTEN_PORTS must be a comma-separated list of TCP ports")
        ports[int(value)] = None
    return ports.keys()


def env_hysteria_port():
    try:
        port = int(os.environ.get("MITA_HY2_PORT", "443"))
    except ValueError as exc:
        raise storage.StateError("MITA_HY2_PORT must be an integer between 1 and 65535") from exc
    if not 1 <= port <= 65535:
        raise storage.StateError("MITA_HY2_PORT must be an integer between 1 and 65535")
    return port


def initialize_state():
    if not storage.USERS_PATH.exists():
        # A first account so clients can connect right away; its password is random.
        storage.write_json(storage.USERS_PATH, [{
            "username": "change-me",
            "password": secrets.token_urlsafe(24),
            "allow_private_ip": False,
            "allow_loopback_ip": False,
            "token": secrets.token_urlsafe(24),
            "legacy_enabled": True,
            "device_limit": 0,
            "devices": [],
        }])

    migrate_users()
    for user in storage.get_users():
        if user.get("password") == storage.PLACEHOLDER_PASSWORD:
            print(
                f"[init] WARNING: user '{user['username']}' still uses the public placeholder password; "
                "reset it in the admin UI",
                flush=True,
            )

    if not storage.SETTINGS_PATH.exists():
        storage.write_json(storage.SETTINGS_PATH, {
            "public_mieru_host": os.environ.get("MITA_PUBLIC_HOST", "localhost").strip() or "localhost",
            "public_mieru_port": env_public_port(),
            "subscription_base_url": os.environ.get("MITA_SUBSCRIPTION_BASE_URL", "http://localhost:8099").rstrip("/"),
            "log_level": "INFO",
            "prefer_ipv4": True,
            "default_allow_private_ip": False,
            "default_allow_loopback_ip": False,
            "postgres_dsn": os.environ.get("MITA_POSTGRES_DSN", "").strip(),
            "contact_email": "",
            "hysteria2_enabled": False,
            "hysteria2_host": os.environ.get("MITA_HY2_HOST", "").strip(),
            "hysteria2_port": env_hysteria_port(),
            "hysteria2_sni": "",
        })

    settings = storage.get_settings()
    if not settings.get("hysteria2_auth_secret") or not settings.get("hysteria2_stats_secret"):
        settings["hysteria2_auth_secret"] = settings.get("hysteria2_auth_secret") or secrets.token_urlsafe(32)
        settings["hysteria2_stats_secret"] = settings.get("hysteria2_stats_secret") or secrets.token_urlsafe(32)
        storage.write_json(storage.SETTINGS_PATH, settings)
    moved = migrate_legacy_sing_box(settings)
    if migrate_to_router(settings) or moved:
        storage.write_json(storage.SETTINGS_PATH, settings)
        print("[init] routing settings moved to the sing-box router model", flush=True)

    rebuild_mita_config()


class MitaReloadError(RuntimeError):
    """Raised when a configuration change could not be applied to mita."""


def persist_and_reload(path, updated, previous):
    """Commit state only if mita accepts the corresponding configuration.

    Caller must hold LOCK through the full read/modify/write/reload sequence.
    """
    try:
        storage.write_json(path, updated)
    except OSError as exc:  # os.replace is atomic, so the previous file is intact.
        raise MitaReloadError(f"unable to save {path.name}: {exc}") from exc
    ok, output = reload_mita()
    if ok:
        return output
    try:
        storage.write_json(path, previous)
    except OSError as exc:
        raise MitaReloadError(
            f"{output or 'mita reload failed'}; rollback of {path.name} also failed: {exc}"
        ) from exc
    # Restore the on-disk mita configuration and retry applying the old state.
    reload_mita()
    raise MitaReloadError(output or "mita reload failed")


def migrate_to_router(settings):
    """Move earlier Mita-side routing data into the sing-box router model."""
    changed = False
    egress = settings.get("egress")
    if isinstance(egress, dict):
        entries = settings.setdefault("outbounds", [])
        names = {entry["name"] for entry in entries}
        for proxy in egress.get("proxies") or []:  # plain SOCKS5 proxies become sing-box outbounds
            name = proxy.get("name")
            if not isinstance(name, str) or name in names:
                continue
            outbound = {"type": "socks", "version": "5", "server": proxy.get("host"), "server_port": proxy.get("port")}
            auth = proxy.get("socks5Authentication") or {}
            if auth.get("user"):
                outbound.update(username=auth["user"], password=auth.get("password", ""))
            entries.append({"name": name, "outbound": outbound, "port": outbounds.allocate_outbound_port(entries),
                            "password": secrets.token_urlsafe(24)})
            names.add(name)
        if egress.get("proxies"):
            egress["proxies"] = []
            changed = True
        kept = []
        for rule in egress.get("rules") or []:
            if not isinstance(rule, dict):
                continue
            rule = dict(rule)
            if len(rule.get("proxyNames") or []) > 1:
                rule["proxyNames"] = rule["proxyNames"][:1]
                changed = True
            wildcard = "*" in (rule.get("domainNames") or []) or "*" in (rule.get("ipRanges") or [])
            if wildcard:
                changed = True
                rule["domainNames"] = [d for d in rule.get("domainNames") or [] if d != "*"]
                rule["ipRanges"] = [r for r in rule.get("ipRanges") or [] if r != "*"]
                if not (rule["domainNames"] or rule["ipRanges"] or rule.get("geoUrls")):
                    # A catch-all policy becomes "Everything else".
                    if not settings.get("routing_final"):
                        action = rule.get("action")
                        settings["routing_final"] = "block" if action == "REJECT" else \
                            (rule.get("proxyNames") or ["direct"])[0] if action == "PROXY" else "direct"
                    continue
            kept.append(rule)
        egress["rules"] = kept
    for item, snap in list((settings.get("geo_snapshots") or {}).items()):
        if isinstance(snap.get("domains"), list) or isinstance(snap.get("ip_ranges"), list):
            rule = {}
            if snap.get("domains"):
                rule["domain_suffix"] = snap["domains"]
            if snap.get("ip_ranges"):
                rule["ip_cidr"] = snap["ip_ranges"]
            if rule:
                rule_set = {"version": 2, "rules": [rule]}
                path, digest = geo.write_geo_rule_set(rule_set)
                settings["geo_snapshots"][item] = {
                    "source": snap.get("source", "json"), "updated_at": snap.get("updated_at"),
                    "sha256": digest, "file": path.name, **geo.rule_set_counts(rule_set)}
            else:
                settings["geo_snapshots"].pop(item)
            changed = True
    if "router_password" not in settings:
        routing.ensure_router_password(settings)
        changed = True
    return changed


def migrate_legacy_sing_box(settings):
    """Turn the old single built-in sing-box into an outbound plus a routing policy."""
    old = settings.pop("sing_box", None)
    if not old:
        return False
    entries = settings.setdefault("outbounds", [])
    if isinstance(old.get("outbound"), dict) and not any(e["name"] == outbounds.LEGACY_SING_BOX_NAME for e in entries):
        port = outbounds.SING_BOX_FIRST_PORT if all(e["port"] != outbounds.SING_BOX_FIRST_PORT for e in entries) else outbounds.allocate_outbound_port(entries)
        entries.append({"name": outbounds.LEGACY_SING_BOX_NAME, "outbound": old["outbound"], "port": port,
                        "password": old.get("password") or secrets.token_urlsafe(24)})
    domains, ranges, urls = old.get("domains", []), old.get("ip_ranges", []), old.get("geo_urls", [])
    if domains or ranges or urls:
        egress = settings.setdefault("egress", {})
        egress.setdefault("proxies", [])
        rules = egress.setdefault("rules", [])
        limit = routing.EGRESS_RULE_DESTINATION_LIMIT
        chunks = max(1, -(-max(len(domains), len(ranges)) // limit))
        for index in reversed(range(chunks)):
            rule = {"name": "sing-box" if index == 0 else f"sing-box ({index + 1})",
                    "domainNames": domains[index * limit:(index + 1) * limit],
                    "ipRanges": ranges[index * limit:(index + 1) * limit],
                    "action": "PROXY", "proxyNames": [outbounds.LEGACY_SING_BOX_NAME]}
            if index == 0 and urls:
                rule["geoUrls"] = urls
            rules.insert(0, rule)
        snapshot = old.get("geo_snapshot")
        if urls and snapshot:
            settings.setdefault("geo_snapshots", {})[urls[0]] = {
                "domains": snapshot.get("domains", []), "ip_ranges": snapshot.get("ip_ranges", []),
                "skipped": snapshot.get("skipped", []), "updated_at": old.get("geo_updated_at"),
            }
    return True


def build_mita_config(users, settings):
    """Construct the Mita config without filesystem or subprocess side effects."""
    dns_policy = "PREFER_IPv4" if settings.get("prefer_ipv4", True) else "USE_FIRST_IP"
    mita_users = []
    for user in users:
        access = {
            "allowPrivateIP": bool(user.get("allow_private_ip", False)),
            # The admin panel and sing-box listen on the host's loopback (host networking).
            "allowLoopbackIP": False,
        }
        if user.get("legacy_enabled", True):
            mita_users.append({
                "name": user["username"],
                "password": user["password"],
                **access,
            })
        for device in user.get("devices", []):
            mita_users.append({
                "name": device["mita_username"],
                "password": device["password"],
                **access,
            })

    config = {
        "portBindings": [{"port": port, "protocol": "TCP"} for port in mieru_listen_ports()],
        "users": mita_users,
        "loggingLevel": settings.get("log_level", "INFO"),
        "dns": {"dualStack": dns_policy},
    }
    if routing.routing_active(settings):
        config["egress"] = routing.managed_egress(settings)
    return config


def rebuild_mita_config():
    with storage.LOCK:
        config = build_mita_config(storage.get_users(), storage.get_settings())
        storage.write_json(storage.MITA_CONFIG_PATH, config)


def reload_mita():
    try:
        rebuild_mita_config()
        proc = subprocess.run(
            ["/usr/bin/mita", "reload"],
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
            timeout=10,
            env=os.environ.copy(),
        )
        return proc.returncode == 0, proc.stdout.strip()
    except Exception as exc:
        return False, str(exc)
