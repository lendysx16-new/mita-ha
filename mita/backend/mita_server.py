import json
import os
import subprocess

from . import backups, helper, outbounds, routing, storage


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
    try:
        logs = helper.run("mieru-initialize", {
            "root": str(storage.DATA_DIR), "available": outbounds.sing_box_available(),
        })
    except ValueError as exc:
        raise storage.StateError(str(exc)) from exc
    for line in logs:
        print(line, flush=True)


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
    result = helper.run("mieru-migrate-router", {"settings": settings, "root": str(storage.DATA_DIR)})
    settings.clear()
    settings.update(result["settings"])
    return result["changed"]


def migrate_legacy_sing_box(settings):
    result = helper.run("mieru-migrate-legacy", {"settings": settings, "root": str(storage.DATA_DIR)})
    settings.clear()
    settings.update(result["settings"])
    return result["changed"]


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
