"""Check credential initialization, generated configuration and path confinement."""
import hashlib
import importlib.util
import json
import sqlite3
from contextlib import closing
from pathlib import Path
import tempfile
import tomllib
import unittest
from unittest import mock

SPEC = importlib.util.spec_from_file_location("local_demo", Path(__file__).resolve().parents[1] / "scripts/local.py")
local = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(local)


class LocalTests(unittest.TestCase):
    def test_private_initialization_is_consistent_and_does_not_overwrite(self):
        with tempfile.TemporaryDirectory() as root:
            folder = Path(root) / "demo"
            config = local.settings(Path(root), {})
            local.initialize(folder, plain_http=True, config=config)
            token = (folder / "agent.token").read_text().strip()
            with closing(sqlite3.connect(folder / "control.sqlite")) as database:
                database.row_factory = sqlite3.Row
                credentials = dict(database.execute("SELECT * FROM nodes").fetchone())
                self.assertEqual(database.execute("PRAGMA user_version").fetchone()[0], 13)
                self.assertEqual(database.execute("SELECT count(*) FROM frps_client_events").fetchone()[0], 0)
            agent = tomllib.loads((folder / "agent.toml").read_text())
            server = tomllib.loads((folder / "server.toml").read_text())
            self.assertEqual(credentials["token_sha256"], hashlib.sha256(token.encode()).hexdigest())
            self.assertEqual("local-demo", agent["clientID"])
            self.assertEqual(agent["telemetry"]["tokenFile"], str(folder / "agent.token"))
            self.assertEqual(credentials["id"], 1)
            self.assertNotIn("credentialsFile", server["monitor"])
            self.assertEqual(server["monitor"]["githubAdminIDs"], [])
            self.assertEqual(server["monitor"]["historyDataPath"], "")
            self.assertNotIn("historyEnabled", server["monitor"])
            self.assertFalse((folder / "history").exists())
            for old in ("admin.token", "admin.json", "credentials.json", "probes.json"):
                self.assertFalse((folder / old).exists())
            self.assertTrue(agent["telemetry"]["allowInsecureLoopback"])
            self.assertFalse(agent["telemetry"]["probeEnabled"])
            self.assertNotIn("configManagement", agent["telemetry"])
            self.assertNotIn("store", agent)
            self.assertFalse((folder / "managed").exists())
            self.assertEqual(server["monitor"]["retentionDays"], 7)
            self.assertEqual(server["monitor"]["databaseFile"], str(folder / "control.sqlite"))
            self.assertNotIn(token, (folder / "agent.toml").read_text())
            self.assertNotEqual(token, (folder / "frp.token").read_text().strip())
            self.assertEqual(folder.stat().st_mode & 0o777, 0o700)
            for path in folder.iterdir():
                self.assertEqual(path.stat().st_mode & 0o777, 0o600)
            with self.assertRaises(ValueError):
                local.initialize(folder, plain_http=True, config=config)
            self.assertEqual(token, (folder / "agent.token").read_text().strip())

    def test_env_is_literal_allowlisted_and_process_values_win(self):
        with tempfile.TemporaryDirectory() as root:
            root = Path(root)
            (root / ".env").write_text('PRIVATE_KEY=$(never)\nFRP_AGENT_NAME="测试节点"\nFRP_MONITOR_PORT=17402\n')
            config = local.settings(root, {"FRP_MONITOR_PORT": "17403"})
            self.assertEqual(config["FRP_MONITOR_PORT"], 17403)
            self.assertEqual(config["FRP_AGENT_NAME"], "测试节点")
            self.assertNotIn("PRIVATE_KEY", config)
            with self.assertRaises(ValueError):
                local.settings(root, {"FRP_AGENT_NAME": "$(not-executed)"})

    def test_probe_initialization_requires_explicit_opt_in(self):
        with tempfile.TemporaryDirectory() as root:
            root = Path(root)
            folder = root / "demo"
            local.initialize(folder, plain_http=True, probes=True, config=local.settings(root, {}))
            config = tomllib.loads((folder / "agent.toml").read_text())
            self.assertTrue(config["telemetry"]["probeEnabled"])
            self.assertTrue(config["telemetry"]["probeAllowPrivate"])
            with closing(sqlite3.connect(folder / "control.sqlite")) as database:
                document = json.loads(database.execute("SELECT probe_json FROM settings").fetchone()[0])
            tasks = document["nodes"][0]["tasks"]
            self.assertEqual(document["nodes"][0]["agent_id"], "1")
            self.assertEqual(tasks[0]["target"], "127.0.0.1:17000")

    def test_github_ids_are_positive_exact_and_unique(self):
        for invalid in ("example", "0", "-1", "001", "1.0", "1,1", "1,", "1,,2", "1, 1", "９", str(2**63), ",".join(map(str, range(1, 34)))):
            with self.assertRaises(ValueError):
                local.github_admin_ids(invalid)
        self.assertEqual(local.github_admin_ids(" 42, 9223372036854775807 "), [42, 2**63 - 1])

    def test_env_size_limit_preserves_boundary_and_regular_parsing(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            path = root / '.env'
            content = b'export FRP_AGENT_NAME="boundary node"\nFRP_MONITOR_PORT=17402 # local\n#'
            path.write_bytes(content + b'x' * (1024 * 1024 - len(content)))
            config = local.settings(root, {})
            self.assertEqual(config['FRP_AGENT_NAME'], 'boundary node')
            self.assertEqual(config['FRP_MONITOR_PORT'], 17402)
            with path.open('ab') as stream:
                stream.write(b'x')
            with self.assertRaisesRegex(ValueError, 'size limit'):
                local.settings(root, {})

    def test_github_login_copies_secret_and_uses_allowlist_without_token_fallback(self):
        with tempfile.TemporaryDirectory() as root:
            root = Path(root).resolve()
            secret = root / "oauth🛰secret"
            local.private(secret, "example-client-secret\n")
            env = {"FRP_GITHUB_CLIENT_ID": "example-client-id", "FRP_GITHUB_CLIENT_SECRET_FILE": str(secret),
                   "FRP_GITHUB_CALLBACK_URL": "https://monitor.example.invalid/api/admin/v1/auth/github/callback", "FRP_GITHUB_ADMIN_IDS": "42, 9007199254740993", "FRP_MONITOR_HISTORY_DATA_PATH": "history🛰", "FRP_MONITOR_RETENTION_DAYS": "365", "FRP_AGENT_IFACE": "eth🛰"}
            config = local.settings(root, env)
            folder = root / "demo🛰"
            local.initialize(folder, plain_http=True, config=config)
            content = (folder / "server.toml").read_text()
            monitor = tomllib.loads(content)["monitor"]
            self.assertEqual(monitor["githubAdminIDs"], [42, 9007199254740993])
            self.assertEqual(monitor["githubClientSecretFile"], str(folder / "github.secret"))
            self.assertEqual((folder / "github.secret").stat().st_mode & 0o777, 0o600)
            self.assertNotIn("example-client-secret", content)
            self.assertEqual(monitor["historyDataPath"], str(folder / "history🛰"))
            self.assertFalse((folder / "history🛰").exists())
            agent = tomllib.loads((folder / "agent.toml").read_text())
            self.assertEqual(agent["telemetry"]["iface"], "eth🛰")
            self.assertEqual(agent["auth"]["tokenSource"]["file"]["path"], str(folder / "frp.token"))
            for changed in ({"FRP_GITHUB_CLIENT_ID": ""}, {"FRP_GITHUB_ADMIN_IDS": "bad login"}, {"FRP_GITHUB_CALLBACK_URL": "http://example.invalid/callback"}, {"FRP_MONITOR_HISTORY_DATA_PATH": "../outside"}):
                with self.subTest(changed=changed), self.assertRaises(ValueError):
                    local.settings(root, {**env, **changed})

    def test_history_path_is_optional_and_confined_to_private_runtime(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            destination = root / "demo"
            self.assertEqual(local._history_directory("", destination), "")
            self.assertEqual(local._history_directory("history", destination), str(destination / "history"))
            self.assertEqual(local._history_directory(str(destination / "metrics/history"), destination), str(destination / "metrics/history"))
            for name in ("..", "../outside", ".", str(root / "outside"), "control.sqlite", "agent.token/cache"):
                with self.subTest(name=name), self.assertRaises(ValueError):
                    local._history_directory(name, destination)
            destination.mkdir(mode=0o700)
            (destination / "public").mkdir(mode=0o755)
            (destination / "file").write_text("not a directory")
            for name in ("public", "file", "file/cache"):
                with self.subTest(name=name), self.assertRaises(ValueError):
                    local._history_directory(name, destination)

    def test_github_secret_matches_server_byte_limits_and_whitespace_rules(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            source = root / "oauth-secret"
            config = {**local.settings(root, {}), "FRP_GITHUB_CLIENT_SECRET_FILE": str(source)}
            cases = [("a" * 8, True), ("a" * 256, True), ("密钥AB", True), ("  abcdefgh\n", True),
                     ("a" * 7, False), ("a" * 257, False), ("密" * 86, False),
                     ("abcd efgh", False), ("abcd\tefgh", False), ("abcd\nefgh", False), ("abcd\0efgh", False)]
            for index, (value, valid) in enumerate(cases):
                with self.subTest(value_length=len(value.encode()), valid=valid):
                    source.write_text(value, encoding="utf-8")
                    source.chmod(0o600)
                    staging = root / str(index)
                    staging.mkdir(mode=0o700)
                    if valid:
                        local.github_config(config, staging, staging)
                        self.assertEqual((staging / "github.secret").read_text(), value.strip() + "\n")
                    else:
                        with self.assertRaises(ValueError):
                            local.github_config(config, staging, staging)
                        self.assertFalse((staging / "github.secret").exists())

    def test_private_reader_rejects_oversize_public_and_linked_inputs(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            source = root / "input"
            local.private(source, "12345678")
            self.assertEqual(local.read_private(source, 8), b"12345678")
            with self.assertRaises(ValueError):
                local.read_private(source, 7)
            source.chmod(0o644)
            with self.assertRaises(ValueError):
                local.read_private(source)

    def test_paths_stay_in_private_data(self):
        with tempfile.TemporaryDirectory() as root, mock.patch.object(local, "ROOT", Path(root)):
            for name in ("../outside", "data/../other", "data", "/tmp/outside"):
                with self.subTest(name=name), self.assertRaises(ValueError):
                    local.directory(name)
            self.assertEqual(local.directory("data/demo"), Path(root) / "data/demo")

    def test_tls_generation_failure_removes_only_its_staging_directory(self):
        with tempfile.TemporaryDirectory() as root:
            root = Path(root)
            keep = root / "keep"
            keep.write_text("existing")
            with mock.patch.object(local.subprocess, "run", return_value=mock.Mock(returncode=1)):
                with self.assertRaises(ValueError):
                    local.initialize(root / "demo", config=local.settings(root, {}))
            self.assertEqual(list(root.iterdir()), [keep])


if __name__ == "__main__":
    unittest.main()
