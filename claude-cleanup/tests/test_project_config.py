from __future__ import annotations

import contextlib
import importlib.util
import io
import os
import pathlib
import tempfile
import unittest
from unittest import mock

SCRIPT = pathlib.Path(__file__).parents[1] / "scripts" / "claude_cleanup.py"
SPEC = importlib.util.spec_from_file_location("claude_cleanup_config", SCRIPT)
assert SPEC and SPEC.loader
cleanup = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(cleanup)


class ProjectConfigTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = pathlib.Path(temp.name)
        self.config = self.root / ".env"
        patcher = mock.patch.object(cleanup, "PROJECT_ENV_FILE", self.config)
        patcher.start()
        self.addCleanup(patcher.stop)
        patcher = mock.patch.dict(os.environ)
        patcher.start()
        self.addCleanup(patcher.stop)
        os.environ.pop(cleanup.REPORT_DAYS_KEY, None)

    def test_missing_file_and_unrelated_keys_use_default(self):
        self.assertEqual(cleanup.configured_days(None), 60)
        self.config.write_text("# 默认配置\nUNRELATED=value\n", encoding="utf-8")
        self.assertEqual(cleanup.configured_days(None), 60)

    def test_file_accepts_quotes_comments_and_utf8(self):
        for value in ("14", "'14'", '"14"', "14 # 两周", ' "14" # 两周'):
            with self.subTest(value=value):
                self.config.write_text(f"# 统计窗口\nCLAUDE_CLEANUP_DAYS = {value}\n", encoding="utf-8")
                self.assertEqual(cleanup.configured_days(None), 14)

    def test_priority_skips_invalid_lower_priority_sources(self):
        self.config.write_text("CLAUDE_CLEANUP_DAYS=invalid\n", encoding="utf-8")
        os.environ[cleanup.REPORT_DAYS_KEY] = "30"
        self.assertEqual(cleanup.configured_days(None), 30)
        os.environ[cleanup.REPORT_DAYS_KEY] = "invalid"
        self.assertEqual(cleanup.configured_days(7), 7)

    def test_values_must_be_positive_integers(self):
        for value in ("", "0", "-1", "1.5", "two", "1 2", "${DAYS}", "$(echo 7)", '"7'):
            with self.subTest(value=value):
                self.config.write_text(f"CLAUDE_CLEANUP_DAYS={value}\n", encoding="utf-8")
                with self.assertRaisesRegex(ValueError, "必须是正整数"):
                    cleanup.configured_days(None)
        for value in ("", "0", "-2", "${DAYS}"):
            with self.subTest(environment=value), mock.patch.dict(os.environ, {cleanup.REPORT_DAYS_KEY: value}):
                with self.assertRaisesRegex(ValueError, "必须是正整数"):
                    cleanup.configured_days(None)
        for value in (0, -1):
            with self.subTest(cli=value), self.assertRaisesRegex(ValueError, "--days 必须是正整数"):
                cleanup.configured_days(value)

    def test_unknown_keys_are_not_executed_or_exported(self):
        marker = self.root / "must-not-exist"
        old_home = os.environ.get("HOME")
        self.config.write_text(f"HOME=/invalid\nUNRELATED=$(touch {marker})\nCLAUDE_CLEANUP_DAYS=21\n", encoding="utf-8")
        self.assertEqual(cleanup.configured_days(None), 21)
        self.assertEqual(os.environ.get("HOME"), old_home)
        self.assertFalse(marker.exists())

    def test_help_works_with_invalid_config(self):
        self.config.write_text("CLAUDE_CLEANUP_DAYS=invalid\n", encoding="utf-8")
        with contextlib.redirect_stdout(io.StringIO()) as output, self.assertRaises(SystemExit) as result:
            cleanup.main(["--help"])
        self.assertEqual(result.exception.code, 0)
        self.assertIn("--days", output.getvalue())

    def test_invalid_config_fails_before_reading_user_state(self):
        self.config.write_text("CLAUDE_CLEANUP_DAYS=0\n", encoding="utf-8")
        with mock.patch.object(pathlib.Path, "home") as home, contextlib.redirect_stderr(io.StringIO()) as errors:
            self.assertEqual(cleanup.main(["--context"]), 2)
        home.assert_not_called()
        self.assertIn("配置错误", errors.getvalue())
        self.assertIn("CLAUDE_CLEANUP_DAYS 必须是正整数", errors.getvalue())

    def test_cli_days_override_reaches_report(self):
        self.config.write_text("CLAUDE_CLEANUP_DAYS=invalid\n", encoding="utf-8")
        os.environ[cleanup.REPORT_DAYS_KEY] = "invalid"
        with (
            mock.patch.object(pathlib.Path, "home", return_value=self.root),
            mock.patch.object(cleanup, "read_json", return_value={}),
            mock.patch.object(cleanup, "scan_usage", return_value={}) as scan,
            mock.patch.object(cleanup, "context_report", return_value=["report"]) as report,
            contextlib.redirect_stdout(io.StringIO()),
        ):
            self.assertEqual(cleanup.main(["--context", "--days", "9"]), 0)
        scan.assert_called_once_with(self.root, 9)
        report.assert_called_once_with(self.root, {}, 9, {})


if __name__ == "__main__":
    unittest.main()
