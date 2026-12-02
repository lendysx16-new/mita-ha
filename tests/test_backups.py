"""PostgreSQL backup snapshot, retention, and worker regression tests."""
import hashlib
import time
import sys
import io
import json
import tarfile
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "mita"))
from backend import backups, mita_server, postgres, storage  # noqa: E402

from _helper_setup import ensure_helper


setUpModule = ensure_helper


class BackupTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.patcher = mock.patch.object(storage, "DATA_DIR", self.root)
        self.patcher.start()
        self.addCleanup(self.patcher.stop)
        (self.root / "users.json").write_text('[{"username":"first","token":"secret"}]', encoding="utf-8")
        (self.root / "settings.json").write_text(
            '{"postgres_dsn":"postgresql://user:password@db/db","contact_email":"support@example.com"}',
            encoding="utf-8",
        )
        (self.root / "mita-server.json").write_text('{"users":[]}', encoding="utf-8")
        (self.root / "mita-state").mkdir()
        (self.root / "mita-state" / "metrics.pb").write_bytes(b"metrics")
        (self.root / "mita.log").write_text("private log record\n", encoding="utf-8")
        (self.root / "log-forwarder-state.json").write_text('{"offset":900}', encoding="utf-8")

    def test_restore_round_trip_preserves_operational_state(self):
        payload, names, checksum = backups.build_backup_archive()
        destination = self.root / "restored"
        with mock.patch.object(storage, "DATA_DIR", destination):
            backups.restore_backup_archive(payload, checksum, "postgresql://new-host/mita")
            with self.assertRaisesRegex(ValueError, "empty data directory"):
                backups.restore_backup_archive(payload, checksum)

        self.assertEqual(
            {path.relative_to(destination).as_posix() for path in destination.rglob("*") if path.is_file()},
            set(names),
        )
        for name in set(names) - {"settings.json"}:
            self.assertEqual((destination / name).read_bytes(), (self.root / name).read_bytes())
        settings = json.loads((destination / "settings.json").read_text())
        self.assertEqual(settings["postgres_dsn"], "postgresql://new-host/mita")
        self.assertEqual(settings["contact_email"], "support@example.com")

    def test_interrupted_restore_blocks_start_and_can_be_retried(self):
        payload, _, checksum = backups.build_backup_archive()
        destination = self.root / "restored"

        def interrupt(*_):
            (destination / "users.json").write_text("[]")
            (destination / backups.RESTORE_STAGE).mkdir()
            raise KeyboardInterrupt

        with mock.patch.object(storage, "DATA_DIR", destination):
            with mock.patch.object(backups, "install_backup_archive", side_effect=interrupt):
                with self.assertRaises(KeyboardInterrupt):
                    backups.restore_backup_archive(payload, checksum)
            with self.assertRaisesRegex(storage.StateError, "restore was interrupted"):
                mita_server.initialize()
            backups.restore_backup_archive(payload, checksum)
        self.assertFalse((destination / backups.RESTORE_MARKER).exists())
        self.assertEqual((destination / "users.json").read_bytes(), (self.root / "users.json").read_bytes())
        self.assertTrue((destination / "settings.json").exists())

    def test_restore_rejects_corruption_and_unsafe_archive_without_writing(self):
        buffer = io.BytesIO()
        with tarfile.open(fileobj=buffer, mode="w:gz") as archive:
            archive.addfile(tarfile.TarInfo("mita-state/../../escape"))
        payload = buffer.getvalue()
        destination = self.root / "restored"
        with mock.patch.object(storage, "DATA_DIR", destination):
            with self.assertRaisesRegex(ValueError, "checksum mismatch"):
                backups.restore_backup_archive(payload, "invalid")
            with self.assertRaisesRegex(ValueError, "unsupported or duplicate path"):
                backups.restore_backup_archive(payload, hashlib.sha256(payload).hexdigest())
        self.assertEqual(list(destination.iterdir()), [])

    def test_snapshot_includes_userdata_settings_config_and_metrics_only(self):
        payload, names, checksum = backups.build_backup_archive()
        self.assertEqual(hashlib.sha256(payload).hexdigest(), checksum)
        self.assertEqual(names, [
            "users.json", "settings.json", "mita-server.json", "mita-state/metrics.pb"
        ])
        with tarfile.open(fileobj=io.BytesIO(payload), mode="r:gz") as archive:
            self.assertEqual(sorted(archive.getnames()), sorted(names))
            self.assertEqual(archive.extractfile("mita-state/metrics.pb").read(), b"metrics")
            self.assertIn(b'"token":"secret"', archive.extractfile("users.json").read())
            self.assertIn(b'"contact_email"', archive.extractfile("settings.json").read())
            for item in archive:
                self.assertEqual(item.mode, 0o600)
        self.assertNotIn(b"private log record", payload)
        self.assertNotIn("mita.log", names)
        self.assertNotIn("log-forwarder-state.json", names)

    def test_missing_user_database_and_symlinks_fail_closed(self):
        (self.root / "users.json").unlink()
        with self.assertRaisesRegex(RuntimeError, "required file missing"):
            backups.build_backup_archive()
        (self.root / "users.json").write_text("[]", encoding="utf-8")
        (self.root / "mita-state" / "link").symlink_to(self.root / "users.json")
        with self.assertRaisesRegex(RuntimeError, "symlinks"):
            backups.build_backup_archive()

    def test_snapshot_limits_size_before_upload(self):
        with mock.patch.object(backups, "BACKUP_MAX_UNCOMPRESSED_BYTES", 8):
            with self.assertRaisesRegex(RuntimeError, "maximum uncompressed size"):
                backups.build_backup_archive()

    def test_database_inserts_archive_and_prunes_to_thirty(self):
        connection = mock.MagicMock()
        cursor = connection.cursor.return_value.__enter__.return_value
        cursor.fetchone.return_value = (3,)
        driver = SimpleNamespace(
            connect=mock.Mock(return_value=connection),
            Binary=mock.Mock(side_effect=lambda b: b),
        )
        with mock.patch.object(postgres, "psycopg2", driver):
            result = backups.save_postgres_backup("postgresql://db", "startup")
        self.assertEqual(result["reason"], "startup")
        self.assertEqual(result["count"], 3)
        self.assertIn("users.json", result["file_names"])
        statements = [
            (call.args[0], call.args[1:] if len(call.args) > 1 else ())
            for call in cursor.execute.call_args_list
        ]
        self.assertTrue(any("CREATE TABLE IF NOT EXISTS mita_backups" in q for q, _ in statements))
        self.assertTrue(any("INSERT INTO mita_backups" in q for q, _ in statements))
        self.assertTrue(any("DELETE FROM mita_backups" in q for q, _ in statements))
        self.assertEqual(
            [args[0][0] for q, args in statements if "INSERT INTO mita_backups" in q],
            ["startup"],
        )
        self.assertEqual(
            [args[0] for q, args in statements if "DELETE FROM mita_backups" in q],
            [(30,)],
        )
        connection.close.assert_called_once()
        driver.connect.assert_called_once_with("postgresql://db", **postgres.PG_CONNECT_OPTIONS)
        self.assertEqual(postgres.PG_CONNECT_OPTIONS["tcp_user_timeout"], 60000)

    def test_worker_runs_on_start_and_after_24_hours(self):
        saved = []

        def save(_dsn, reason):
            saved.append(reason)
            return {"reason": reason, "count": len(saved)}

        # Scheduler calls monotonic before/after the first snapshot,
        # then before/after the next snapshot at the 24-hour mark.
        with (
            mock.patch.object(postgres, "psycopg2", object()),
            mock.patch.object(storage, "get_settings", return_value={"postgres_dsn": "postgresql://db"}),
            mock.patch.object(backups, "save_postgres_backup", side_effect=save),
            mock.patch.object(time, "monotonic", side_effect=[0, 0, 86401, 86401]),
            mock.patch.object(time, "sleep", side_effect=[None, StopIteration]),
        ):
            with self.assertRaises(StopIteration):
                backups.backup_db_worker()
        self.assertEqual(saved, ["startup", "scheduled"])
        self.assertEqual(backups.get_backup_status()["backup_count"], 2)

    def test_worker_retries_failed_backup_without_crashing_service(self):
        with (
            mock.patch.object(postgres, "psycopg2", object()),
            mock.patch.object(storage, "get_settings", return_value={"postgres_dsn": "postgresql://db"}),
            mock.patch.object(backups, "save_postgres_backup", side_effect=RuntimeError("secret DSN")),
            mock.patch.object(time, "monotonic", side_effect=[0, 0]),
            mock.patch.object(time, "sleep", side_effect=StopIteration),
        ):
            with self.assertRaises(StopIteration):
                backups.backup_db_worker()
        self.assertEqual(backups.get_backup_status()["last_error"], "RuntimeError")
        self.assertNotIn("secret", backups.get_backup_status()["last_error"])

    def test_worker_retries_quickly_while_awgm_box_starts(self):
        dsn = "postgresql://db"
        with (
            mock.patch.object(postgres, "psycopg2", object()),
            mock.patch.object(storage, "get_settings", return_value={"postgres_dsn": dsn, "postgres_outbound": "proxy"}),
            mock.patch.object(backups, "save_postgres_backup", side_effect=[
                postgres.PgRouteError("awgm-box is not running"), {"reason": "startup", "count": 1},
            ]) as backup,
            mock.patch.object(time, "monotonic", side_effect=[0, 0, 1, 5, 5]),
            mock.patch.object(time, "sleep", side_effect=[None, None, StopIteration]) as sleep,
        ):
            with self.assertRaises(StopIteration):
                backups.backup_db_worker()
        self.assertEqual(sleep.call_args_list, [mock.call(1), mock.call(4), mock.call(1)])
        self.assertEqual(backup.call_args_list, [mock.call(dsn, "startup")] * 2)
        self.assertTrue(backups.get_backup_status()["connected"])
        self.assertEqual(backups.get_backup_status()["last_error"], "")


    def test_dropped_connection_reports_the_real_error_not_interface_error(self):
        class DriverError(Exception):
            pass

        class OperationalError(DriverError):
            pass

        class InterfaceError(DriverError):
            pass

        connection = mock.MagicMock()
        cursor = connection.cursor.return_value.__enter__.return_value
        cursor.execute.side_effect = [None, OperationalError(
            "server closed the connection unexpectedly\n\tThis probably means the server terminated abnormally")]
        connection.rollback.side_effect = InterfaceError("connection already closed")
        driver = SimpleNamespace(connect=mock.Mock(return_value=connection), Binary=lambda b: b,
                                 Error=DriverError)
        dsn = "postgresql://mita:s3cret%21@db.example:5432/mita"
        with mock.patch.object(postgres, "psycopg2", driver):
            with self.assertRaises(OperationalError):
                backups.save_postgres_backup(dsn, "startup")
            connection.commit.assert_not_called()
            connection.close.assert_called_once()
            cursor.execute.side_effect = OperationalError(
                "server closed the connection unexpectedly\n\tThis probably means the server terminated abnormally")

            with (
                mock.patch.object(storage, "get_settings", return_value={"postgres_dsn": dsn}),
                mock.patch.object(time, "monotonic", side_effect=[0, 0]),
                mock.patch.object(time, "sleep", side_effect=StopIteration),
            ):
                with self.assertRaises(StopIteration):
                    backups.backup_db_worker()
        error = backups.get_backup_status()["last_error"]
        self.assertEqual(error, "OperationalError: server closed the connection unexpectedly")

        leaky = DriverError(f'connection to "{dsn}" failed: password=s3cret! rejected')
        with mock.patch.object(postgres, "psycopg2", driver):
            text = postgres.db_error_text(leaky, dsn)
            self.assertNotIn("s3cret", text)
            self.assertNotIn("db.example:5432/mita", text)
            self.assertNotIn("p w", postgres.db_error_text(DriverError("bad password 'p w'"), "host=db password='p w' user=x"))


if __name__ == "__main__":
    unittest.main()
