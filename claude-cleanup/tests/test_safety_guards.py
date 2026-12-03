from __future__ import annotations

import contextlib
import importlib.util
import io
import json
import os
import pathlib
import sys
import tempfile
import unittest
from unittest import mock


SCRIPT = pathlib.Path(__file__).parents[1] / "scripts" / "claude_cleanup.py"
SPEC = importlib.util.spec_from_file_location("claude_cleanup_safety", SCRIPT)
assert SPEC and SPEC.loader
cleanup = importlib.util.module_from_spec(SPEC)
sys.modules[SPEC.name] = cleanup
SPEC.loader.exec_module(cleanup)


class SafetyGuardTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.home = pathlib.Path(temporary.name)
        self.claude = self.home / ".claude"
        self.claude.mkdir()
        environment = mock.patch.dict(os.environ)
        environment.start()
        self.addCleanup(environment.stop)
        os.environ.pop("CLAUDE_CONFIG_DIR", None)

    def assert_only_partial_backup(self):
        backups = list((self.home / "ClaudeBackups").iterdir())
        self.assertEqual(len(backups), 1)
        self.assertEqual(backups[0].suffix, ".partial")
        self.assertFalse((backups[0] / "manifest.json").exists())

    def test_backup_rejects_same_size_file_corruption(self):
        source = self.claude / "history.jsonl"
        source.write_bytes(b"before")
        copytree = cleanup.shutil.copytree

        def corrupt(source_dir, destination, **kwargs):
            result = copytree(source_dir, destination, **kwargs)
            (destination / "history.jsonl").write_bytes(b"broken")
            return result

        with mock.patch.object(cleanup.shutil, "copytree", side_effect=corrupt):
            with self.assertRaisesRegex(RuntimeError, "备份校验失败"):
                cleanup.create_backup(self.home)
        self.assertEqual(source.read_bytes(), b"before")
        self.assert_only_partial_backup()

    def test_backup_rejects_same_size_identity_corruption(self):
        identity = self.home / ".claude.json"
        identity.write_bytes(b'{"userID":"before"}')
        copy2 = cleanup.shutil.copy2

        def corrupt(source, destination, **kwargs):
            result = copy2(source, destination, **kwargs)
            destination.write_bytes(b'{"userID":"broken"}')
            return result

        with mock.patch.object(cleanup.shutil, "copy2", side_effect=corrupt):
            with self.assertRaisesRegex(RuntimeError, r"~/.claude.json 备份校验失败"):
                cleanup.create_backup(self.home)
        self.assertEqual(identity.read_bytes(), b'{"userID":"before"}')
        self.assert_only_partial_backup()

    def test_backup_preserves_links_and_empty_directories(self):
        outside = self.home / "outside"
        outside.mkdir()
        (outside / "private").write_text("untouched", encoding="utf-8")
        (self.claude / "linked-directory").symlink_to("../outside", target_is_directory=True)
        (self.claude / "broken-link").symlink_to("missing-target")
        (self.claude / "empty").mkdir()
        (self.claude / "regular").write_bytes(b"data")
        backup = cleanup.create_backup(self.home)
        copied = backup / "dot-claude"
        self.assertTrue((copied / "linked-directory").is_symlink())
        self.assertEqual(os.readlink(copied / "linked-directory"), "../outside")
        self.assertTrue((copied / "broken-link").is_symlink())
        self.assertEqual(os.readlink(copied / "broken-link"), "missing-target")
        self.assertTrue((copied / "empty").is_dir())
        self.assertEqual((outside / "private").read_text(encoding="utf-8"), "untouched")
        manifest = json.loads((backup / "manifest.json").read_text(encoding="utf-8"))
        self.assertEqual((manifest["files"], manifest["regularFileBytes"]), (1, 4))
        self.assertFalse(manifest["claudeJsonCopied"])
        self.assertIn("sha256", manifest["verification"])

    def test_backup_rejects_changed_directory_paths_or_link_targets(self):
        (self.claude / "empty").mkdir()
        (self.claude / "link").symlink_to("first-target")
        copytree = cleanup.shutil.copytree

        def corrupt(source_dir, destination, *args, **kwargs):
            # shutil.copytree recursively calls its module attribute; corrupt only the root.
            result = copytree(source_dir, destination, *args, **kwargs)
            destination = pathlib.Path(destination)
            if pathlib.Path(source_dir) == self.claude:
                if change == "directory":
                    (destination / "empty").rename(destination / "different")
                else:
                    (destination / "link").unlink()
                    (destination / "link").symlink_to("other-target")
            return result

        for change in ("directory", "link"):
            with self.subTest(change=change), mock.patch.object(cleanup.shutil, "copytree", side_effect=corrupt):
                with self.assertRaisesRegex(RuntimeError, "备份校验失败"):
                    cleanup.create_backup(self.home)
        self.assertTrue((self.claude / "empty").is_dir())
        self.assertEqual(os.readlink(self.claude / "link"), "first-target")
        self.assertTrue(all(path.suffix == ".partial" for path in (self.home / "ClaudeBackups").iterdir()))

    def test_settings_backups_never_overwrite_with_frozen_time(self):
        source = self.claude / "settings.json"
        source.write_text('{"env":{"VALUE":"before"}}', encoding="utf-8")
        instant = cleanup.dt.datetime.now()
        with mock.patch.object(cleanup.dt, "datetime") as clock:
            clock.now.return_value = instant
            first = cleanup.backup_settings(self.home)
            source.write_text('{"env":{"VALUE":"after"}}', encoding="utf-8")
            second = cleanup.backup_settings(self.home)
        self.assertNotEqual(first, second)
        self.assertEqual(cleanup.read_json(first)["env"]["VALUE"], "before")
        self.assertEqual(cleanup.read_json(second)["env"]["VALUE"], "after")
        self.assertEqual(len(list(self.claude.glob("settings.json.bak-*"))), 2)

    def test_conflicting_modes_fail_before_reading_configuration(self):
        operations = ("--context", "--measure", "--backup-settings", "--check-settings", "--probe")
        combinations = [["--audit", operation] for operation in operations]
        combinations += [[report, helper] for report in operations[:2] for helper in operations[2:]]
        source = self.claude / "settings.json"
        source.write_text('{"env":{}}', encoding="utf-8")
        for arguments in combinations:
            with (
                self.subTest(arguments=arguments),
                mock.patch.object(cleanup, "configured_days", side_effect=AssertionError("must not read .env")),
                mock.patch.object(cleanup, "read_json", side_effect=AssertionError("must not read user files")),
                mock.patch.object(pathlib.Path, "home", return_value=self.home),
                contextlib.redirect_stderr(io.StringIO()) as errors,
            ):
                self.assertEqual(cleanup.main(arguments), 2)
                self.assertIn("参数错误", errors.getvalue())
        self.assertEqual(list(self.home.iterdir()), [self.claude])
        self.assertEqual(list(self.claude.iterdir()), [source])
        self.assertEqual(source.read_text(encoding="utf-8"), '{"env":{}}')

    def test_supported_mode_combinations_are_preserved(self):
        source = self.claude / "settings.json"
        source.write_text('{"env":{}}', encoding="utf-8")
        with (
            mock.patch.object(pathlib.Path, "home", return_value=self.home),
            mock.patch.object(cleanup, "scan_usage", return_value={}) as scan,
            mock.patch.object(cleanup, "context_report", return_value=[]) as report,
            mock.patch.object(cleanup, "measure_report", return_value=[]) as measure,
            contextlib.redirect_stdout(io.StringIO()),
        ):
            self.assertEqual(cleanup.main(["--context", "--measure", "--days", "60"]), 0)
            scan.assert_called_once()
            report.assert_called_once()
            measure.assert_called_once()
        with (
            mock.patch.object(pathlib.Path, "home", return_value=self.home),
            mock.patch.object(cleanup, "probe", return_value="好") as probe,
            contextlib.redirect_stdout(io.StringIO()),
        ):
            self.assertEqual(cleanup.main(["--backup-settings", "--check-settings", "--probe", "--days", "60"]), 0)
            probe.assert_called_once()
        self.assertEqual(len(list(self.claude.glob("settings.json.bak-*"))), 1)


if __name__ == "__main__":
    unittest.main()
