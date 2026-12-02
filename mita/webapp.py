#!/usr/bin/env python3
import argparse
import os
import signal
import socket
import subprocess
import sys
import tarfile
import tempfile
import threading
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

from backend import (  # noqa: E402
    admin_api, backups, client_catalog, geo, helper, http_base, hysteria, log_forwarder, mita_server, outbound_health,
    outbound_subscriptions, outbounds, public_api, routing, storage,
)


def start_go_http_server(private_port, port, command):
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as listener:
        listener.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        listener.bind(("127.0.0.1", port))
        listener.listen(64)
        fd = listener.fileno()
        env = {**os.environ,
               "MITA_HTTP_LISTEN_FD": str(fd),
               "MITA_HTTP_UPSTREAM": f"http://127.0.0.1:{private_port}",
               "MITA_HTTP_DATA_DIR": str(storage.DATA_DIR),
               "MITA_HTTP_USERS": str(storage.USERS_PATH),
               "MITA_HTTP_WEB_DIR": str(http_base.WEB_DIR),
               "MITA_HTTP_CATALOG": str(client_catalog.CLIENT_CATALOG_PATH)}
        return subprocess.Popen([helper.helper_bin(), command], pass_fds=(fd,), env=env)


def serve():
    admin_host = "127.0.0.1"
    admin = http_base.Server((admin_host, 0), admin_api.AdminHandler)
    sub = http_base.Server(("127.0.0.1", 0), public_api.SubscriptionHandler)
    hy2_auth = http_base.Server(("127.0.0.1", hysteria.HY2_AUTH_PORT), public_api.HysteriaAuthHandler)

    stop_bridge = threading.Event()
    routing.load_applied_proxy_outbounds()
    hysteria.sync_hysteria2_config()
    public = start_go_http_server(sub.server_port, http_base.SUB_PORT, "serve-public")
    try:
        admin_front = start_go_http_server(admin.server_port, http_base.ADMIN_PORT, "serve-admin")
    except BaseException:
        public.terminate()
        public.wait()
        raise
    db_status = tempfile.TemporaryDirectory(prefix="mita-db-status-")
    backups.NATIVE_STATUS_PATH = Path(db_status.name) / "backup.json"
    log_forwarder.NATIVE_STATUS_PATH = Path(db_status.name) / "logs.json"
    try:
        db_worker = subprocess.Popen([helper.helper_bin(), "database-worker"], stdin=subprocess.PIPE, env={
            **os.environ, "MITA_HTTP_DATA_DIR": str(storage.DATA_DIR), "MITA_DB_STATUS_DIR": db_status.name,
        })
    except BaseException:
        for process in (public, admin_front):
            process.terminate()
            process.wait()
        db_status.cleanup()
        raise
    http_failed = threading.Event()

    def shutdown_handler(signum, frame):
        threading.Thread(target=admin.shutdown, daemon=True).start()
        threading.Thread(target=sub.shutdown, daemon=True).start()
        threading.Thread(target=hy2_auth.shutdown, daemon=True).start()

    signal.signal(signal.SIGTERM, shutdown_handler)
    signal.signal(signal.SIGINT, shutdown_handler)

    def supervise_http(process, label):
        code = process.wait()
        if not stop_bridge.is_set():
            print(f"[web] Go {label} HTTP server exited ({code})", flush=True)
            http_failed.set()
            admin.shutdown()

    threading.Thread(target=sub.serve_forever, name="subscription-server-private", daemon=True).start()
    for process, label in ((public, "public"), (admin_front, "admin")):
        threading.Thread(target=supervise_http, args=(process, label),
                         name=f"{label}-http-supervisor", daemon=True).start()
    threading.Thread(target=hy2_auth.serve_forever, name="hysteria2-auth", daemon=True).start()
    threading.Thread(target=hysteria.hysteria2_config_worker, args=(stop_bridge,), name="hysteria2-config", daemon=True).start()
    threading.Thread(target=hysteria.hysteria2_traffic_worker, args=(stop_bridge,), name="hysteria2-traffic", daemon=True).start()
    threading.Thread(target=supervise_http, args=(db_worker, "database-worker"),
                     name="database-worker-supervisor", daemon=True).start()
    if outbounds.sing_box_available():
        threading.Thread(target=routing.supervise_sing_box, args=(stop_bridge,), name="awgm-box-supervisor", daemon=True).start()
        threading.Thread(target=geo.geo_refresh_worker, args=(stop_bridge,), name="github-geo-refresh", daemon=True).start()
        threading.Thread(target=outbound_health.outbound_health_worker, args=(stop_bridge,), name="outbound-health", daemon=True).start()
        threading.Thread(target=outbound_subscriptions.subscription_refresh_worker, args=(stop_bridge,), name="outbound-subscriptions", daemon=True).start()
    print(f"[web] admin UI listening on {admin_host}:{http_base.ADMIN_PORT}", flush=True)
    print(f"[web] subscription server listening on 127.0.0.1:{http_base.SUB_PORT}", flush=True)
    try:
        admin.serve_forever()
    finally:
        stop_bridge.set()
        db_worker.stdin.close()
        for process in (public, admin_front, db_worker):
            if process.poll() is None:
                process.terminate()
                try:
                    process.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()
        sub.shutdown()
        hy2_auth.shutdown()
        with storage.LOCK:
            routing.SING_BOX.stop()
        admin.server_close()
        sub.server_close()
        hy2_auth.server_close()
        backups.NATIVE_STATUS_PATH = None
        log_forwarder.NATIVE_STATUS_PATH = None
        db_status.cleanup()
    if http_failed.is_set():
        raise SystemExit(1)


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--init", action="store_true")
    parser.add_argument("--restore-postgres", metavar="BACKUP", help="latest or a numeric backup ID")
    args = parser.parse_args()
    if args.restore_postgres:
        dsn = os.environ.get("MITA_POSTGRES_DSN", "").strip()
        if not dsn:
            parser.error("set MITA_POSTGRES_DSN to the database containing the backup")
        try:
            backup_id = None if args.restore_postgres == "latest" else int(args.restore_postgres)
            identifier = backups.restore_postgres_backup(dsn, backup_id)
        except (ValueError, OSError, RuntimeError, tarfile.TarError) as exc:
            parser.exit(1, f"Restore failed: {exc}\n")
        except Exception:
            parser.exit(1, "Restore failed while reading PostgreSQL. Check the DSN and table access.\n")
        print(f"Restored PostgreSQL backup {identifier}")
        raise SystemExit(0)
    try:
        if not admin_api.admin_password():
            raise storage.StateError("set MITA_ADMIN_PASSWORD to a password of at least 24 characters")
        mita_server.initialize()
        if args.init and not os.environ.get("MITA_CONTROL_SOCKET"):
            routing.record_applied_proxy_outbounds(persist=True)
    except (storage.StateError, ValueError, OSError) as exc:
        parser.exit(1, f"Startup failed: {exc}\n")
    if not args.init:
        serve()
