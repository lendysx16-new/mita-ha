"""Hysteria 2 auth, subscription, ACL, and accounting regressions."""
import base64
import http.client
import socket
import subprocess
import urllib
from datetime import datetime
import sys
import json
import os
import tempfile
import threading
import time
import unittest
from pathlib import Path
from unittest import mock


sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "mita"))
from backend import admin_api, http_base, hysteria, mita_server, public_api, routing, storage, subscription_feed, traffic_stats  # noqa: E402

from _helper_setup import ensure_helper


setUpModule = ensure_helper


class HysteriaTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        directory = Path(temp.name)
        for name, value in {
            "DATA_DIR": directory,
            "USERS_PATH": directory / "users.json",
            "SETTINGS_PATH": directory / "settings.json",
            "MITA_CONFIG_PATH": directory / "mita-server.json",
            "HY2_CONFIG_PATH": directory / "hysteria2.yaml",
            "HY2_TRAFFIC_PATH": directory / "hysteria2-traffic.json",
            "HY2_GENERATION_PATH": directory / "hysteria-generation",
        }.items():
            patch = mock.patch.object(hysteria if name.startswith("HY2_") else storage, name, value)
            patch.start()
            self.addCleanup(patch.stop)
        # The backend modules are shared by every test file; restart_mita() records what Mita runs.
        self.addCleanup(setattr, routing, "APPLIED_ROUTER", routing.APPLIED_ROUTER)
        self.addCleanup(setattr, routing, "APPLIED_EGRESS", routing.APPLIED_EGRESS)
        self.original_last = hysteria.HY2_LAST_ACCOUNTS
        self.original_pending = set(hysteria.HY2_PENDING_KICKS)
        hysteria.HY2_LAST_ACCOUNTS = None
        hysteria.HY2_PENDING_KICKS.clear()
        self.addCleanup(self.restore_hysteria_state)

        storage.write_json(storage.USERS_PATH, [{
            "username": "alice", "password": "secret:with:colon", "token": "x" * 32,
            "legacy_enabled": True, "allow_private_ip": False,
            "devices": [{"id": "a" * 16, "mita_username": "dev_abc", "password": "secret-dev",
                         "hwid": "myphone123456", "model": "Phone"}],
        }])
        storage.write_json(storage.SETTINGS_PATH, {
            "public_mieru_host": "vpn.example.com", "public_mieru_port": 2022,
            "subscription_base_url": "https://vpn.example.com",
            "hysteria2_enabled": True, "hysteria2_host": "hy.example.com",
            "hysteria2_sni": "hy.example.com", "hysteria2_port": 443,
            "hysteria2_auth_secret": "a-very-long-secret-for-http-auth",
            "hysteria2_stats_secret": "another-secret-for-stats",
        })
        hysteria.HY2_GENERATION_PATH.write_text("server-1")

    def restore_hysteria_state(self):
        hysteria.HY2_LAST_ACCOUNTS = self.original_last
        hysteria.HY2_PENDING_KICKS.clear()
        hysteria.HY2_PENDING_KICKS.update(self.original_pending)

    def test_subscription_has_both_protocols_and_same_device_identity(self):
        user = storage.get_users()[0]
        profile = subscription_feed.subscription_yaml(user, {"username": "dev_abc", "password": "secret-dev", "label": "Phone"})
        self.assertIn("type: mieru", profile)
        self.assertIn("type: hysteria2", profile)
        self.assertIn("skip-cert-verify: false", profile)
        self.assertIn('"Hysteria 2 alice · Phone"', profile)
        self.assertIn('"hy.example.com"', profile)
        self.assertEqual(hysteria.hy2_authenticate(hysteria.hy2_credential("dev_abc", "secret-dev")), "dev_abc")
        self.assertIsNone(hysteria.hy2_authenticate(hysteria.hy2_credential("dev_abc", "wrong")))
        self.assertEqual(hysteria.hy2_authenticate(hysteria.hy2_credential("alice", "secret:with:colon")), "alice")
        self.assertIsNone(hysteria.hy2_authenticate("not-a-credential"))
        self.assertIsNone(hysteria.hy2_authenticate(hysteria.hy2_credential("пользователь", "secret")))
        invalid_unicode = base64.urlsafe_b64encode(b'["\\ud800","secret"]').decode().rstrip("=")
        self.assertIsNone(hysteria.hy2_authenticate(invalid_unicode))

        settings = storage.get_settings()
        settings["hysteria2_enabled"] = False
        storage.write_json(storage.SETTINGS_PATH, settings)
        self.assertEqual(subscription_feed.subscription_yaml(user).count("type: mieru"), 1)
        self.assertNotIn("type: hysteria2", subscription_feed.subscription_yaml(user))

    def test_auth_api_refuses_deleted_device_and_never_registers_one(self):
        server = http_base.Server(("127.0.0.1", 0), public_api.HysteriaAuthHandler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(thread.join, 5)
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)

        def auth(path, password):
            conn = http.client.HTTPConnection("127.0.0.1", server.server_port, timeout=5)
            try:
                conn.request("POST", path, json.dumps({"auth": password}),
                             {"Content-Type": "application/json"})
                response = conn.getresponse()
                return response.status, json.loads(response.read())
            finally:
                conn.close()

        path = "/auth/a-very-long-secret-for-http-auth"
        credential = hysteria.hy2_credential("dev_abc", "secret-dev")
        self.assertEqual(auth(path, credential), (200, {"ok": True, "id": "dev_abc"}))
        self.assertEqual(auth(path, hysteria.hy2_credential("пользователь", "secret")),
                         (200, {"ok": False, "id": ""}))
        self.assertEqual(auth("/auth/wrong", credential)[0], 404)
        users = storage.get_users()
        users[0]["devices"] = []
        users[0]["legacy_enabled"] = False
        storage.write_json(storage.USERS_PATH, users)
        self.assertEqual(auth(path, credential), (200, {"ok": False, "id": ""}))
        self.assertEqual(len(storage.get_users()[0]["devices"]), 0)

    def test_acl_uses_same_router_and_private_ip_permissions(self):
        users = storage.get_users()
        settings = storage.get_settings()
        users[0]["allow_private_ip"] = True
        settings["outbounds"] = [{"name": "nl", "port": 1081, "password": "socks-secret",
                                  "outbound": {"type": "socks", "server": "provider.example", "server_port": 1080}}]
        settings["router_password"] = "router-secret"
        config = hysteria.hysteria2_config(settings, users)
        self.assertEqual(config["listen"], ":443")
        self.assertEqual(config["outbounds"][0]["socks5"]["addr"], "127.0.0.1:1180")
        self.assertEqual(len(config["outbounds"]), 1)
        self.assertEqual(len(config["acl"]["rules"]), 3)
        self.assertIn('auth.id in [', config["acl"]["rules"][1]["match"])
        self.assertIn('cidr("127.0.0.0/8")', config["acl"]["rules"][0]["match"])
        self.assertIn('cidr("10.0.0.0/8")', config["acl"]["rules"][1]["match"])
        self.assertEqual(config["acl"]["rules"][-1], {"outbound": "router"})

    def test_existing_host_certificate_paths_are_used(self):
        with mock.patch.dict(os.environ, {
            "MITA_HY2_TLS_CERT": "/certs/live/vpn.example.com/fullchain.pem",
            "MITA_HY2_TLS_KEY": "/certs/live/vpn.example.com/privkey.pem",
        }):
            config = hysteria.hysteria2_config(storage.get_settings(), storage.get_users())
        self.assertEqual(config["tls"], {
            "cert": "/certs/live/vpn.example.com/fullchain.pem",
            "key": "/certs/live/vpn.example.com/privkey.pem",
        })

    def test_invalid_hysteria_env_port_is_reported_without_crashing(self):
        for value in ("oops", "0", "65536", "-1"):
            with self.subTest(value=value), mock.patch.dict(os.environ, {"MITA_HY2_PORT": value}):
                with self.assertRaisesRegex(storage.StateError, "MITA_HY2_PORT must be an integer"):
                    mita_server.env_hysteria_port()
        with mock.patch.dict(os.environ, {"MITA_HY2_PORT": "8443"}):
            self.assertEqual(mita_server.env_hysteria_port(), 8443)

    def test_sync_does_not_restart_unnecessarily_and_kicks_rotated_credentials(self):
        with mock.patch.object(hysteria, "hy2_api", return_value={}) as api:
            hysteria.sync_hysteria2_config()
            first = hysteria.HY2_CONFIG_PATH.read_bytes()
            mtime = hysteria.HY2_CONFIG_PATH.stat().st_mtime_ns
            hysteria.sync_hysteria2_config()
            self.assertEqual(hysteria.HY2_CONFIG_PATH.stat().st_mtime_ns, mtime)
            self.assertEqual(first, hysteria.HY2_CONFIG_PATH.read_bytes())
            users = storage.get_users()
            users[0]["devices"][0]["password"] = "rotated"
            storage.write_json(storage.USERS_PATH, users)
            hysteria.sync_hysteria2_config()
            api.assert_called_once_with("/kick", method="POST", payload=["dev_abc"])
            self.assertIsNone(hysteria.hy2_authenticate(hysteria.hy2_credential("dev_abc", "secret-dev")))

    def test_hysteria_counters_are_added_to_mita_counters(self):
        with mock.patch.object(hysteria, "hy2_api", return_value={"alice": {"tx": 1024, "rx": 4096}}):
            hysteria.poll_hysteria2_traffic()
        rows = hysteria.hy2_traffic_rows()
        self.assertEqual(rows["alice"]["day_down"], "4.0KiB")
        self.assertEqual(rows["alice"]["day_up"], "1.0KiB")
        with mock.patch.object(traffic_stats, "get_mita_user_traffic", return_value=[{
            "username": "alice", "day_down": "1KiB", "day_up": "2KiB",
            "week_down": "1KiB", "week_up": "2KiB", "month_down": "1KiB", "month_up": "2KiB",
        }]):
            view = traffic_stats.get_traffic_view()
        self.assertEqual(view[0]["day_down"], "5.0KiB")
        self.assertEqual(view[0]["day_up"], "3.0KiB")

    def test_last_activity_uses_sample_time_and_ignores_unchanged_counters(self):
        base = 500000 * 3600
        polls = [{"alice": {"tx": 0, "rx": 10}}, {"alice": {"tx": 0, "rx": 10}},
                 {"alice": {"tx": 5, "rx": 10}}]
        stamps = []
        with mock.patch.object(hysteria, "hy2_api", side_effect=polls), \
                mock.patch.object(time, "time") as clock:
            for offset in (60, 120, 180):
                clock.return_value = base + offset
                hysteria.poll_hysteria2_traffic()
                view = hysteria.hy2_traffic_rows()["alice"]
                stamps.append(datetime.fromisoformat(view["last_active"].replace("Z", "+00:00")).timestamp())
        self.assertEqual(stamps, [base + 60, base + 60, base + 180])
        self.assertEqual(view["day_down"], "10B")
        self.assertEqual(view["day_up"], "5B")

    def test_cumulative_counters_do_not_double_count_and_survive_restart(self):
        samples = [
            {"alice": {"tx": 1024, "rx": 4096}},
            {"alice": {"tx": 1024, "rx": 4096}},
            {"alice": {"tx": 1536, "rx": 5120}},
        ]
        with mock.patch.object(hysteria, "hy2_api", side_effect=samples) as api:
            for _ in samples:
                hysteria.poll_hysteria2_traffic()
        self.assertEqual(api.call_args_list, [mock.call("/traffic")] * 3)
        self.assertEqual(hysteria.hy2_traffic_rows()["alice"]["day_down"], "5.0KiB")
        self.assertEqual(hysteria.hy2_traffic_rows()["alice"]["day_up"], "1.5KiB")

        # A fresh process can have higher counters than the old one already.
        # Its generation marker still ensures those bytes are all accounted for.
        hysteria.HY2_GENERATION_PATH.write_text("server-2")
        with mock.patch.object(hysteria, "hy2_api", return_value={"alice": {"tx": 2048, "rx": 8192}}):
            hysteria.poll_hysteria2_traffic()
        self.assertEqual(hysteria.hy2_traffic_rows()["alice"]["day_down"], "13.0KiB")
        self.assertEqual(hysteria.hy2_traffic_rows()["alice"]["day_up"], "3.5KiB")

    def test_failed_checkpoint_does_not_clear_hysteria_counters(self):
        with mock.patch.object(hysteria, "hy2_api", return_value={"alice": {"tx": 1024, "rx": 4096}}), \
             mock.patch.object(storage, "write_json", side_effect=OSError("disk full")):
            with self.assertRaises(OSError):
                hysteria.poll_hysteria2_traffic()
        self.assertFalse(hysteria.HY2_TRAFFIC_PATH.exists())

        with mock.patch.object(hysteria, "hy2_api", return_value={"alice": {"tx": 2048, "rx": 6144}}):
            hysteria.poll_hysteria2_traffic()
        self.assertEqual(hysteria.hy2_traffic_rows()["alice"]["day_down"], "6.0KiB")
        self.assertEqual(hysteria.hy2_traffic_rows()["alice"]["day_up"], "2.0KiB")

    def test_sample_is_discarded_if_hysteria_restarts_mid_request(self):
        with mock.patch.object(hysteria, "hy2_generation", side_effect=["server-1", "server-2"]), \
             mock.patch.object(hysteria, "hy2_api", return_value={"alice": {"tx": 1024, "rx": 4096}}):
            with self.assertRaisesRegex(ValueError, "restarted during"):
                hysteria.poll_hysteria2_traffic()
        self.assertFalse(hysteria.HY2_TRAFFIC_PATH.exists())

    def test_old_hourly_history_is_migrated_without_losing_totals(self):
        storage.write_json(hysteria.HY2_TRAFFIC_PATH, {
            "alice": {str(int(time.time() // 3600)): [512, 1024]},
        })
        with mock.patch.object(hysteria, "hy2_api", return_value={"alice": {"tx": 1024, "rx": 2048}}):
            hysteria.poll_hysteria2_traffic()
        self.assertEqual(hysteria.hy2_traffic_rows()["alice"]["day_down"], "3.0KiB")
        self.assertEqual(hysteria.hy2_traffic_rows()["alice"]["day_up"], "1.5KiB")
        self.assertEqual(storage.load_json(hysteria.HY2_TRAFFIC_PATH, {})["version"], 3)

    def test_version_two_history_swaps_once_and_keeps_raw_counter_baseline(self):
        hour = str(int(time.time() // 3600))
        storage.write_json(hysteria.HY2_TRAFFIC_PATH, {
            "version": 2, "hours": {"alice": {hour: [40, 400]}},
            "counters": {"alice": [40, 400]}, "generation": hysteria.hy2_generation(),
        })
        old = hysteria.hy2_traffic_rows()["alice"]
        self.assertEqual((old["day_down"], old["day_up"]), ("400B", "40B"))
        with mock.patch.object(hysteria, "hy2_api", return_value={"alice": {"tx": 41, "rx": 405}}):
            hysteria.poll_hysteria2_traffic()
            hysteria.poll_hysteria2_traffic()
        state = storage.load_json(hysteria.HY2_TRAFFIC_PATH, {})
        self.assertEqual(state["version"], 3)
        self.assertEqual(state["counters"]["alice"], [41, 405])
        current = hysteria.hy2_traffic_rows()["alice"]
        self.assertEqual((current["day_down"], current["day_up"]), ("405B", "41B"))

    def test_config_change_flushes_traffic_before_hysteria_restart(self):
        with mock.patch.object(hysteria, "hy2_api", return_value={}), \
             mock.patch.object(hysteria, "poll_hysteria2_traffic") as flush:
            hysteria.sync_hysteria2_config()
            self.assertEqual(flush.call_count, 0)
            settings = storage.get_settings()
            settings["hysteria2_port"] = 8443
            storage.write_json(storage.SETTINGS_PATH, settings)
            hysteria.sync_hysteria2_config()
            flush.assert_called_once_with()

    def test_hysteria_secrets_are_not_exposed_to_admin(self):
        settings = admin_api.admin_settings(storage.get_settings())
        self.assertNotIn("hysteria2_auth_secret", settings)
        self.assertNotIn("hysteria2_stats_secret", settings)

    def test_remote_mita_restart_uses_socket_not_local_process(self):
        socket_path = str(storage.DATA_DIR / "control.sock")
        conn = mock.MagicMock()
        conn.recv.return_value = b'{"ok": true}\n'
        factory = mock.MagicMock()
        factory.return_value.__enter__.return_value = conn
        with mock.patch.dict(os.environ, {"MITA_CONTROL_SOCKET": socket_path}), \
             mock.patch.object(socket, "socket", factory), \
             mock.patch.object(subprocess, "run") as run, \
             mock.patch.object(routing.SING_BOX, "stop"):
            self.assertIn("own container", routing.restart_mita())
            run.assert_not_called()
        conn.connect.assert_called_once_with(socket_path)
        conn.sendall.assert_called_once_with(b"restart\n")

    def test_panel_status_reports_whether_hysteria_answers(self):
        self.addCleanup(hysteria.HY2_STATUS_CACHE.update, at=0.0, value=None)

        def fresh():
            hysteria.HY2_STATUS_CACHE.update(at=0.0, value=None)
            return hysteria.hysteria2_status()

        settings = storage.get_settings()
        settings["hysteria2_enabled"] = False
        storage.write_json(storage.SETTINGS_PATH, settings)
        self.assertEqual(fresh(), {"enabled": False})
        settings["hysteria2_enabled"] = True
        storage.write_json(storage.SETTINGS_PATH, settings)

        status = fresh()  # enabled, but the backend has not written the config yet
        self.assertFalse(status["running"])
        self.assertIn("hysteria-config volume", status["error"])

        storage.write_json(hysteria.HY2_CONFIG_PATH, {"listen": ":443"})
        with mock.patch.object(hysteria, "hy2_api", return_value={"alice": 2, "dev_abc": 1}) as api:
            self.assertEqual(fresh(), {"enabled": True, "running": True, "online": 3, "error": ""})
            api.assert_called_once_with("/online", timeout=1.5)
            hysteria.hysteria2_status()
            api.assert_called_once()  # cached for a few seconds
        with mock.patch.object(hysteria, "hy2_api", side_effect=urllib.error.URLError("refused")):
            status = fresh()
        self.assertFalse(status["running"])
        self.assertIn("docker compose --profile hysteria2 up -d", status["error"])


if __name__ == "__main__":
    unittest.main()
