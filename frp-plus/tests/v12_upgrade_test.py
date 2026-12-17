"""Opt-in cold upgrade and rollback with the pre-Overview release on loopback."""
from contextlib import ExitStack, closing
import json
import os
from pathlib import Path
import shutil
import sqlite3
import sys
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "scripts"))
import local
from smoke import PublicAPI, child, echo_matches, echo_server, port_open, reserve_port, wait_for

BINARY_KEYS = ("FRP_V12_E2E_SERVER", "FRP_V12_E2E_AGENT",
               "FRP_SERVER_BACKUP_E2E_SERVER", "FRP_SERVER_BACKUP_E2E_AGENT")


@unittest.skipUnless(all(os.environ.get(k) for k in BINARY_KEYS), "requires v12 and current binaries")
class UpgradeTest(unittest.TestCase):
    def test_upgrade_and_restore_stopped_installation(self):
        old_server, old_agent, new_server, new_agent = (str(Path(os.environ[k]).resolve()) for k in BINARY_KEYS)
        with tempfile.TemporaryDirectory(prefix="frp-upgrade-") as tmp, ExitStack() as stack:
            base = Path(tmp).resolve()
            ports = [stack.enter_context(reserve_port()) for _ in range(3)]
            control, monitor, remote = [s.getsockname()[1] for s in ports]
            echo = stack.enter_context(echo_server())
            config = local.settings(base, {"FRP_SERVER_PORT": str(control), "FRP_MONITOR_PORT": str(monitor),
                                           "FRP_MONITOR_HISTORY_DATA_PATH": "history"})
            schema = base / "monitor/control/schema.sql"
            schema.parent.mkdir(parents=True)
            shutil.copyfile(ROOT / "monitor/control/testdata/v12.sql", schema)
            with patch.object(local, "ROOT", base):
                runtime = local.initialize(base / "runtime", config=config, probes=True)
            db_path = runtime / "control.sqlite"
            with closing(sqlite3.connect(db_path)) as db, db:
                binding = json.dumps({"server_id": "local", "user": "", "raw_client_id": "local-demo"})
                db.execute("UPDATE nodes SET frp_binding=?,traffic_adjustment_bytes='12345',"
                           "traffic_reset_mode='manual',private_note='kept'", (binding,))
                db.execute("INSERT INTO node_groups(name) VALUES('archived')")
                db.execute("INSERT INTO node_group_members(group_id,node_id) VALUES(1,1)")
            server_config = runtime / "server.toml"
            agent_config = runtime / "agent.toml"
            current_server = server_config.read_text()
            server_config.write_text(current_server.replace("githubAdminIDs", "githubAdminUsers"))
            store = runtime / "managed/store.json"
            store.parent.mkdir(mode=0o700)
            local.private(store, '{"proxies":[],"visitors":[]}\n')
            current_agent = f'store.path = {json.dumps(str(store))}\n' + agent_config.read_text()
            legacy = '\n[telemetry.configManagement]\nroot = ' + json.dumps(str(store.parent)) + '\n'
            agent_config.write_text(current_agent + legacy + 'enabled = true\n')
            api = PublicAPI(monitor, runtime / "local.crt")
            for sock in ports:
                sock.close()

            def start_server(binary):
                proc = stack.enter_context(child("controller", [binary, "-c", str(server_config)], runtime))
                wait_for("listeners", lambda: port_open(control) and port_open(monitor), (proc,), 25)
                return proc

            def connect(server, binary, proxy=True):
                previous = api.node().get("metrics_at")
                proc = stack.enter_context(child("peer", [binary, "-c", str(agent_config)], runtime))

                def ready():
                    node = api.node()
                    return (node["session"] == "online" and node["freshness"] == "fresh"
                            and node.get("metrics_at") and node["metrics_at"] != previous
                            and node["frp"]["control_state"] == "connected"
                            and (not proxy or echo_matches(remote)))

                wait_for("fresh reports and native forwarding", ready, (server, proc), 25)
                return proc

            def stop(*processes):
                for proc in processes:
                    proc.stop()
                    self.assertFalse(proc.forced_stop)

            def samples():
                return sum(point["samples"] for point in api.history()["points"])

            def verify_db(path, version):
                with closing(sqlite3.connect(path.as_uri() + "?mode=ro", uri=True)) as db:
                    self.assertEqual(db.execute("PRAGMA user_version").fetchone(), (version,))
                    self.assertEqual(db.execute("PRAGMA integrity_check").fetchone(), ("ok",))
                    self.assertEqual(db.execute("PRAGMA foreign_key_check").fetchall(), [])
                    self.assertEqual(db.execute("SELECT private_note,traffic_adjustment_bytes FROM nodes").fetchone(),
                                     ("kept", "12345"))
                    tables = {r[0] for r in db.execute("SELECT name FROM sqlite_master WHERE type='table'")}
                    if version == 12:
                        self.assertEqual(db.execute("SELECT name FROM node_groups").fetchone(), ("archived",))
                        self.assertIn("config_audit_entries", tables)
                    else:
                        self.assertFalse({"config_audit_entries", "config_operations", "node_groups"} & tables)
                        self.assertEqual(db.execute("SELECT count(*) FROM tunnel_instances WHERE source!='server'").fetchone(), (0,))
                    return {r[0] for r in db.execute("SELECT instance_id FROM tunnel_instances WHERE source='server'")}

            # Finish the empty Store opt-out on the previous release, leaving native data in place.
            server = start_server(old_server)
            stop(connect(server, old_agent, proxy=False))
            store_bytes = store.read_bytes()
            proxy = ('\n[[proxies]]\nname = "upgrade-echo"\ntype = "tcp"\nlocalIP = "127.0.0.1"\n'
                     f'localPort = {echo}\nremotePort = {remote}\n')
            opted_out = current_agent + legacy + 'enabled = false\n' + proxy
            agent_config.write_text(opted_out)
            peer = connect(server, old_agent)
            wait_for("host and probe history", lambda: samples() and api.history()["probes"][0]["samples"],
                     (server, peer), 30)
            before = samples()
            stop(peer)
            # Agent first: remove the retired settings before starting the new binary.
            agent_config.write_text(current_agent + proxy)
            stop(connect(server, new_agent))
            agent_config.write_text(opted_out)
            stop(server)
            ids = verify_db(db_path, 12)
            self.assertTrue(ids)
            saved = shutil.copytree(runtime, base / "before")

            server_config.write_text(current_server)
            agent_config.write_text(current_agent + proxy)
            server = start_server(new_server)
            self.assertGreaterEqual(samples(), before)
            # Server first: an opted-out old Agent can keep reporting and forwarding.
            stop(connect(server, old_agent))
            peer = connect(server, new_agent)
            wait_for("new native observation", lambda: len(verify_db(db_path, 13)) > len(ids), (server, peer), 25)
            stop(peer, server)
            archive, = runtime.glob("control.sqlite.pre-v13-v12-*.sqlite")
            self.assertEqual(archive.stat().st_mode & 0o777, 0o600)
            self.assertEqual(verify_db(archive, 12), ids)
            self.assertTrue(ids < verify_db(db_path, 13))
            self.assertEqual(store.read_bytes(), store_bytes)

            # Roll back the complete tree, including the matching history, before starting either old process.
            runtime.rename(base / "upgraded")
            saved.rename(runtime)
            self.assertEqual(verify_db(db_path, 12), ids)
            server = start_server(old_server)
            self.assertGreaterEqual(samples(), before)
            stop(connect(server, old_agent), server)
            self.assertEqual(store.read_bytes(), store_bytes)
