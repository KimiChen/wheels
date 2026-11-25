#!/usr/bin/env python3
"""Exercise the backup wrapper without running the production manager or database.

Run with: python3 packaging/test_backup.py
The stub replaces only `ledger backup`; gzip, locking, file cleanup and rotation
are the real packaging script, operating in a temporary directory.
"""

import fcntl
import gzip
import json
import os
from pathlib import Path
import signal
import sqlite3
import subprocess
import sys
import tempfile
import time
import unittest


SCRIPT = Path(__file__).with_name("backup.sh")
FAKE_MANAGER = r'''#!PYTHON
import json
import os
from pathlib import Path
import sys
import time

out = Path(sys.argv[sys.argv.index("--out") + 1])
with open(os.environ["CALL_LOG"], "a") as log:
    log.write(json.dumps({"out": str(out), "args": sys.argv[1:], "pid": os.getpid()}) + "\n")
mode = os.environ.get("FAKE_MODE", "success")
if mode in ("fail", "wait"):
    partial = out.with_suffix(".partial")
    for suffix in ("", "-journal", "-wal", "-shm"):
        Path(str(partial) + suffix).write_bytes(b"unfinished")
    if mode == "wait":
        Path(os.environ["READY_FILE"]).write_text("ready")
        time.sleep(60)
    sys.exit(9)
out.write_bytes(Path(os.environ["SOURCE_DB"]).read_bytes())
if mode == "collision":
    Path(str(out) + ".gz").write_bytes(b"occupied")
'''


class BackupWrapperTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="backup-wrapper-test-")
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.config = self.root / "config"
        self.config.mkdir()
        self.dest = self.root / "backups"
        self.dest.mkdir()
        self.source = self.root / "source.db"
        with sqlite3.connect(self.source) as connection:
            connection.execute("CREATE TABLE fixture(value TEXT)")
            connection.execute("INSERT INTO fixture VALUES (?)", ("fixture" * 1000,))
        (self.config / "server.toml").write_text(
            "[storage]\npath = " + json.dumps(str(self.source)) + "\n",
            encoding="utf-8",
        )
        self.manager = self.root / "fake-manager"
        self.manager.write_text(
            FAKE_MANAGER.replace("#!PYTHON", "#!" + sys.executable, 1),
            encoding="utf-8",
        )
        self.manager.chmod(0o700)
        self.call_log = self.root / "manager-calls.jsonl"
        self.env = {
            **os.environ,
            "DB_CONFIG": str(self.config),
            "DEST": str(self.dest),
            "MANAGER_BIN": str(self.manager),
            "RESERVE_BYTES": str(2 * 1024**3),
            "KEEP": "14",
            "BUDGET": str(20 * 1024**3),
            "CALL_LOG": str(self.call_log),
            "SOURCE_DB": str(self.source),
            "READY_FILE": str(self.root / "child-ready"),
        }

    def run_backup(self, **env):
        return subprocess.run(
            ["/bin/sh", str(SCRIPT)],
            env={**self.env, **env},
            capture_output=True,
            text=True,
            timeout=30,
        )

    def assert_success(self, result):
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def calls(self):
        if not self.call_log.exists():
            return []
        return [json.loads(line) for line in self.call_log.read_text().splitlines()]

    def completed(self):
        return sorted(
            path for path in self.dest.iterdir()
            if path.name.startswith("proxy-manager.")
            and (path.name.endswith(".db") or path.name.endswith(".db.gz"))
        )

    def seed_backup(self, day, content, compressed=False):
        path = self.dest / f"proxy-manager.202601{day:02d}T000000Z.db"
        if compressed:
            path = Path(str(path) + ".gz")
            with gzip.open(path, "wb") as target:
                target.write(content)
        else:
            path.write_bytes(content)
        os.utime(path, (1767225600 + day * 86400,) * 2)
        return path

    def decoded(self, path):
        return gzip.decompress(path.read_bytes()) if path.suffix == ".gz" else path.read_bytes()

    def disk_model_env(self, available, fail_during_gzip=False):
        """Model free space from real output sizes, injected only into this run.

        A low-space transition requires a newly-created gzip temporary file to
        contain actual bytes; it cannot trigger on a predetermined call count.
        """
        injection = self.root / "python-injection"
        injection.mkdir(exist_ok=True)
        trace = self.root / "disk-usage.jsonl"
        settings = {
            "destination": str(self.dest),
            "trace": str(trace),
            "available": available,
            "reserve": int(self.env["RESERVE_BYTES"]),
            "fail_during_gzip": fail_during_gzip,
            "baseline": {p.name: p.stat().st_size for p in self.dest.iterdir() if p.is_file()},
        }
        source = "_settings = " + repr(settings) + "\n" + r'''
import collections
import json
from pathlib import Path
import shutil

_usage = collections.namedtuple("usage", "total used free")

def _modeled_disk_usage(_path):
    destination = Path(_settings["destination"])
    files = {p.name: p.stat().st_size for p in destination.iterdir() if p.is_file()}
    written = sum(files.values()) - sum(_settings["baseline"].values())
    new_gzip_bytes = sum(size for name, size in files.items()
                         if ".db.gz.partial-" in name and name not in _settings["baseline"])
    free = _settings["available"] - written
    if _settings["fail_during_gzip"] and new_gzip_bytes > 0:
        free = _settings["reserve"] + 2 * 1024**2 - 1
    with open(_settings["trace"], "a") as trace:
        trace.write(json.dumps({"free": free, "written": written,
                                "new_gzip_bytes": new_gzip_bytes}) + "\n")
    total = _settings["available"] + 1024**3
    return _usage(total, total - free, free)

shutil.disk_usage = _modeled_disk_usage
'''
        (injection / "sitecustomize.py").write_text(source, encoding="utf-8")
        existing = self.env.get("PYTHONPATH")
        return {"PYTHONPATH": str(injection) + (os.pathsep + existing if existing else "")}, trace

    def test_success_compresses_verified_database_and_restricts_permissions(self):
        result = self.run_backup()
        self.assert_success(result)
        files = self.completed()
        self.assertEqual(len(files), 1)
        self.assertTrue(files[0].name.endswith(".db.gz"))
        self.assertEqual(self.decoded(files[0]), self.source.read_bytes())
        self.assertEqual(files[0].stat().st_mode & 0o777, 0o600)
        self.assertEqual(len(self.calls()), 1)
        self.assertFalse(any("partial" in p.name for p in self.dest.iterdir()))

    def test_manager_failure_cleans_only_current_partial_and_preserves_backup(self):
        old_data = b"last verified snapshot" * 1000
        self.seed_backup(1, old_data)
        old_partial = self.dest / "proxy-manager.20260102T000000Z.partial"
        old_partial.write_bytes(b"historical evidence")
        unrelated = self.dest / "notes.txt"
        unrelated.write_bytes(b"keep")
        result = self.run_backup(FAKE_MODE="fail")
        self.assertNotEqual(result.returncode, 0)
        calls = self.calls()
        self.assertEqual(len(calls), 1, result.stdout + result.stderr)
        partial = Path(calls[0]["out"]).with_suffix(".partial")
        for suffix in ("", "-journal", "-wal", "-shm"):
            self.assertFalse(Path(str(partial) + suffix).exists(), suffix)
        self.assertEqual([self.decoded(p) for p in self.completed()], [old_data])
        self.assertEqual(old_partial.read_bytes(), b"historical evidence")
        self.assertEqual(unrelated.read_bytes(), b"keep")

    def test_low_space_gate_does_not_start_manager_or_remove_last_backup(self):
        old = self.seed_backup(1, b"preserve", compressed=True)
        original = old.read_bytes()
        result = self.run_backup(RESERVE_BYTES=str(2**62))
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.calls(), [])
        self.assertEqual(old.read_bytes(), original)
        self.assertFalse(any("partial" in p.name for p in self.dest.iterdir()))

    def test_concurrent_run_is_rejected_before_manager_starts(self):
        with (self.dest / ".backup.lock").open("a") as lock:
            fcntl.flock(lock.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
            result = self.run_backup()
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.calls(), [])
        self.assertEqual(self.completed(), [])

    def test_opt_in_rotation_releases_space_before_new_backup(self):
        self.source.write_bytes(b'x' * (4 * 1024**2))
        Path(str(self.source) + '-wal').write_bytes(b'w' * 1024**2)
        olds = [self.seed_backup(day, os.urandom(2 * 1024**2), compressed=True)
                for day in (1, 2, 3)]
        model, _ = self.disk_model_env(int(self.env['RESERVE_BYTES']) + 5 * 1024**2)
        blocked = self.run_backup(KEEP='2', MIN_KEEP='2', **model)
        self.assertNotEqual(blocked.returncode, 0)
        self.assertEqual(self.calls(), [])
        self.assertTrue(all(p.exists() for p in olds))
        result = self.run_backup(PRUNE_BEFORE_BACKUP='1', KEEP='2', MIN_KEEP='2', **model)
        self.assert_success(result)
        self.assertEqual(len(self.calls()), 1)
        self.assertEqual(len(self.completed()), 2)
        self.assertFalse(olds[0].exists())
        self.assertEqual(self.decoded(self.completed()[-1]), self.source.read_bytes())

    def test_early_rotation_failure_preserves_minimum_recovery_points(self):
        olds = [self.seed_backup(day, b'verified-' + bytes([day]), compressed=True)
                for day in (1, 2, 3, 4)]
        result = self.run_backup(PRUNE_BEFORE_BACKUP='1', KEEP='3', MIN_KEEP='3',
                                 BUDGET='1', FAKE_MODE='fail')
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(len(self.calls()), 1)
        self.assertFalse(olds[0].exists())
        self.assertTrue(all(p.exists() for p in olds[1:]))
        self.assertEqual(len(self.completed()), 3)

    def test_headroom_gate_preserves_existing_backups(self):
        old = self.seed_backup(1, b'preserve', compressed=True)
        result = self.run_backup(BACKUP_HEADROOM_BYTES=str(2**62))
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.calls(), [])
        self.assertTrue(old.exists())

    def test_invalid_retention_floor_fails_without_touching_files(self):
        old = self.seed_backup(1, b'preserve', compressed=True)
        for settings in ({'MIN_KEEP': '0'}, {'MIN_KEEP': '4', 'KEEP': '3'},
                         {'BACKUP_HEADROOM_BYTES': '-1'}, {'PRUNE_BEFORE_BACKUP': 'yes'}):
            result = self.run_backup(**settings)
            self.assertNotEqual(result.returncode, 0)
            self.assertTrue(old.exists())
            self.assertEqual(self.calls(), [])

    def test_rotation_counts_plain_and_compressed_backups_and_keeps_unrelated_files(self):
        self.seed_backup(1, b"old plain")
        self.seed_backup(2, b"newer compressed", compressed=True)
        unrelated = self.dest / "operator-backup.db"
        unrelated.write_bytes(b"do not rotate")
        historical = self.dest / "proxy-manager.20260103T000000Z.partial"
        historical.write_bytes(b"unfinished historic")
        result = self.run_backup(KEEP="2")
        self.assert_success(result)
        files = self.completed()
        self.assertEqual(len(files), 2)
        self.assertEqual(
            sorted(self.decoded(p) for p in files),
            sorted([b"newer compressed", self.source.read_bytes()]),
        )
        self.assertTrue(all(p.name.endswith(".db.gz") for p in files))
        self.assertEqual(unrelated.read_bytes(), b"do not rotate")
        self.assertEqual(historical.read_bytes(), b"unfinished historic")

    def test_budget_never_deletes_last_completed_backup(self):
        self.seed_backup(1, b"old" * 1000)
        self.seed_backup(2, b"older gzip" * 1000, compressed=True)
        result = self.run_backup(BUDGET="1")
        self.assert_success(result)
        files = self.completed()
        self.assertEqual(len(files), 1)
        self.assertEqual(self.decoded(files[0]), self.source.read_bytes())

    def test_compression_destination_collision_preserves_verified_database(self):
        result = self.run_backup(FAKE_MODE="collision")
        self.assertNotEqual(result.returncode, 0)
        calls = self.calls()
        self.assertEqual(len(calls), 1, result.stdout + result.stderr)
        out = Path(calls[0]["out"])
        self.assertEqual(out.read_bytes(), self.source.read_bytes())
        self.assertEqual(Path(str(out) + ".gz").read_bytes(), b"occupied")

    def test_preflight_is_read_only_with_existing_destination(self):
        old = self.seed_backup(1, b"preserve without compressing")
        self.dest.chmod(0o755)
        before = {p.name: (p.read_bytes(), p.stat().st_mtime_ns) for p in self.dest.iterdir()}
        result = self.run_backup(BACKUP_PREFLIGHT_ONLY="1")
        self.assert_success(result)
        self.assertIsInstance(json.loads(result.stdout), dict)
        self.assertEqual(self.calls(), [])
        self.assertEqual(
            {p.name: (p.read_bytes(), p.stat().st_mtime_ns) for p in self.dest.iterdir()},
            before,
        )
        self.assertEqual(self.dest.stat().st_mode & 0o777, 0o755)
        self.assertTrue(old.exists())

    def test_preflight_does_not_create_missing_destination(self):
        self.dest.rmdir()
        result = self.run_backup(BACKUP_PREFLIGHT_ONLY="1")
        self.assert_success(result)
        self.assertIsInstance(json.loads(result.stdout), dict)
        self.assertEqual(self.calls(), [])
        self.assertFalse(self.dest.exists())

    def test_compression_recovery_accepts_matching_complete_pair(self):
        content = b"verified before interruption" * 1000
        old = self.seed_backup(1, content)
        packed = self.seed_backup(1, content, compressed=True)
        result = self.run_backup()
        self.assert_success(result)
        self.assertFalse(old.exists())
        self.assertEqual(self.decoded(packed), content)
        self.assertEqual(len(self.calls()), 1)
        self.assertEqual(len(self.completed()), 2)

    def test_compression_recovery_rejects_mismatched_pair_without_deleting_either(self):
        old = self.seed_backup(1, b"original verified data")
        packed = self.seed_backup(1, b"different content", compressed=True)
        before = (old.read_bytes(), packed.read_bytes())
        result = self.run_backup()
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual((old.read_bytes(), packed.read_bytes()), before)
        self.assertEqual(self.calls(), [])

    def test_sigterm_reaps_child_before_cleaning_current_partial(self):
        old = self.seed_backup(1, b"last good backup", compressed=True)
        process = subprocess.Popen(
            ["/bin/sh", str(SCRIPT)],
            env={**self.env, "FAKE_MODE": "wait"},
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
        )
        try:
            deadline = time.monotonic() + 5
            ready = Path(self.env["READY_FILE"])
            while not ready.exists() and process.poll() is None and time.monotonic() < deadline:
                time.sleep(0.02)
            self.assertTrue(ready.exists(), "backup child never reached its write phase")
            process.send_signal(signal.SIGTERM)
            stdout, stderr = process.communicate(timeout=15)
            self.assertNotEqual(process.returncode, 0, stdout + stderr)
            call = self.calls()[0]
            with self.assertRaises(ProcessLookupError):
                os.kill(call["pid"], 0)
            partial = Path(call["out"]).with_suffix(".partial")
            for suffix in ("", "-journal", "-wal", "-shm"):
                self.assertFalse(Path(str(partial) + suffix).exists())
            self.assertEqual(self.decoded(old), b"last good backup")
        finally:
            if process.poll() is None:
                process.kill()
                process.communicate()

    def test_staged_space_check_allows_compressible_backup_below_theoretical_peak(self):
        with sqlite3.connect(self.source) as connection:
            connection.execute("INSERT INTO fixture VALUES (?)", (b"a" * (8 * 1024**2),))
        available = int(self.env["RESERVE_BYTES"]) + 12 * 1024**2
        model, trace = self.disk_model_env(available)
        preflight = self.run_backup(BACKUP_PREFLIGHT_ONLY="1", **model)
        self.assert_success(preflight)
        snapshot = json.loads(preflight.stdout)
        self.assertGreater(available, snapshot["required_before_backup_bytes"])
        self.assertGreater(available, snapshot["required_before_compression_bytes"])
        self.assertLess(available, snapshot["theoretical_new_backup_peak_bytes"])

        result = self.run_backup(**model)
        self.assert_success(result)
        files = self.completed()
        self.assertEqual(len(files), 1)
        self.assertTrue(files[0].name.endswith(".db.gz"))
        self.assertEqual(self.decoded(files[0]), self.source.read_bytes())
        samples = [json.loads(line) for line in trace.read_text().splitlines()]
        self.assertTrue(any(sample["written"] >= self.source.stat().st_size for sample in samples))
        self.assertTrue(all(sample["free"] >= int(self.env["RESERVE_BYTES"]) for sample in samples))

    def test_space_exhausted_after_gzip_writes_preserves_verified_and_existing_backups(self):
        with sqlite3.connect(self.source) as connection:
            connection.execute("INSERT INTO fixture VALUES (?)", (os.urandom(4 * 1024**2),))
        old = self.seed_backup(1, b"previous verified backup", compressed=True)
        old_bytes = old.read_bytes()
        historical = self.dest / "proxy-manager.20260102T000000Z.db.gz.partial-historic"
        historical.write_bytes(b"historical evidence")
        model, trace = self.disk_model_env(
            int(self.env["RESERVE_BYTES"]) + 64 * 1024**2, fail_during_gzip=True,
        )
        result = self.run_backup(**model)
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(len(self.calls()), 1)
        out = Path(self.calls()[0]["out"])
        self.assertEqual(out.read_bytes(), self.source.read_bytes())
        self.assertFalse(Path(str(out) + ".gz").exists())
        self.assertEqual(old.read_bytes(), old_bytes)
        self.assertEqual(historical.read_bytes(), b"historical evidence")
        self.assertEqual(
            [p.name for p in self.dest.iterdir() if "partial" in p.name],
            [historical.name],
        )
        samples = [json.loads(line) for line in trace.read_text().splitlines()]
        depleted = [sample for sample in samples if sample["new_gzip_bytes"] > 0]
        self.assertTrue(depleted, "test must reach an actual gzip write before failing")
        self.assertTrue(all(sample["free"] < int(self.env["RESERVE_BYTES"]) + 2 * 1024**2
                            for sample in depleted))


if __name__ == "__main__":
    unittest.main(verbosity=2)
