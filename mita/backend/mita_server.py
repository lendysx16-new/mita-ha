import json
import os
import secrets
import subprocess

from . import backups, geo, helper, outbounds, routing, storage


def migrate_users():
    result = helper.run("mieru-migrate-users", {"users": storage.get_users(), "now": storage.utc_now()})
    if result["changed"]:
        storage.write_json(storage.USERS_PATH, result["users"])


def normalize_base_url(value):
    return helper.run("base-url", {"value": value})


def normalize_contact_email(value):
    return helper.run("contact-email", {"value": value})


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
    try:
        return helper.run("mieru-ports", {"value": os.environ.get("MITA_MIERU_LISTEN_PORTS", "2022")})
    except ValueError as exc:
        raise storage.StateError(str(exc)) from exc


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
    pass


def persist_and_reload(path, updated, previous):
    with storage.LOCK:
        try:
            with subprocess.Popen(
                [helper.helper_bin(), "mieru-transaction"],
                stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True,
                pass_fds=(storage.LOCK.descriptor,),
            ) as worker:
                def send(value):
                    worker.stdin.write(json.dumps(value) + "\n")
                    worker.stdin.flush()

                send({"path": str(path), "updated": updated, "previous": previous})
                while True:
                    line = worker.stdout.readline()
                    if not line:
                        raise MitaReloadError("Mieru transaction worker stopped unexpectedly")
                    result = json.loads(line)
                    if result.get("phase") == "reload":
                        try:
                            ok, output = reload_mita()
                        except Exception as exc:
                            ok, output = False, str(exc)
                        send({"ok": ok, "output": output or ""})
                        continue
                    if result.get("phase") != "done":
                        raise MitaReloadError("invalid Mieru transaction response")
                    if result.get("error"):
                        raise MitaReloadError(result["error"])
                    return result.get("output", "")
        except (OSError, ValueError) as exc:
            raise MitaReloadError(str(exc)) from exc


def migrate_to_router(settings):
    changed = False
    egress = settings.get("egress")
    if isinstance(egress, dict):
        entries = settings.setdefault("outbounds", [])
        names = {entry["name"] for entry in entries}
        for proxy in egress.get("proxies") or []:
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
    return helper.run("mieru-build-config", {
        "users": users, "settings": settings, "ports": list(mieru_listen_ports()),
        "egress": routing.managed_egress(settings) if routing.routing_active(settings) else None,
    })


def rebuild_mita_config():
    with storage.LOCK:
        config = build_mita_config(storage.get_users(), storage.get_settings())
        storage.write_json(storage.MITA_CONFIG_PATH, config)


def reload_mita():
    try:
        rebuild_mita_config()
        result = helper.run("mieru-reload", {})
        return result["ok"], result["output"]
    except Exception as exc:
        return False, str(exc)
