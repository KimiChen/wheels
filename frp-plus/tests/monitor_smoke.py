#!/usr/bin/env python3
"""Loopback acceptance of the overview, an original frps and one node.

Uses real binaries, TLS and forwarding. SQLite changes simulate local
operator edits and exercise production reload; GitHub OAuth authorization remains
covered by Go tests. No test login endpoint, .env secrets or external host is used.
"""
from __future__ import annotations

import argparse
from contextlib import ExitStack, closing
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import secrets
import signal
import sqlite3
import ssl
import sys
import tempfile
import time
import tomllib
from urllib.parse import urlencode

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import local
from smoke import (Bridge, Child, LOOPBACK, PublicAPI, SmokeFailure, arguments, assert_redacted,
                   child, echo_matches, echo_server, interrupted, port_open,
                   positive_timeout, reserve_port, verify, wait_for, write_private)


def replace_private(path: Path, content: str):
    staging = path.with_name(path.name + ".next")
    write_private(staging, content)
    staging.replace(path)


def stop_cleanly(*processes: Child):
    for process in processes:
        process.stop()
        if process.forced_stop:
            raise SmokeFailure("process required forced shutdown")


def exercise_tunnel(seconds: float, port: int, processes: tuple[Child, ...]):
    until = time.monotonic() + seconds
    while time.monotonic() < until:
        for process in processes:
            process.ensure_running()
        if not echo_matches(port):
            raise SmokeFailure("native FRP forwarding failed during monitor activity")
        time.sleep(.1)


def run(agent: Path, original_frps: Path, overview: Path, timeout: float, history: bool = False):
    with tempfile.TemporaryDirectory(prefix="frp-plus-smoke-") as temporary, ExitStack() as stack:
        root = Path(temporary).resolve()
        reservations = [stack.enter_context(reserve_port()) for _ in range(4)]
        control_socket, monitor_socket, remote_socket, refused_socket = reservations
        control_port, monitor_port, remote_port, refused_port = [sock.getsockname()[1] for sock in reservations]
        echo_port = stack.enter_context(echo_server())
        config = local.settings(root, {"FRP_SERVER_PORT": str(control_port), "FRP_MONITOR_PORT": str(monitor_port),
                                      "FRP_MONITOR_HISTORY_DATA_PATH": "history" if history else "", "FRP_AGENT_NAME": "Smoke public node"})
        folder = local.initialize(root / "runtime", config=config)
        database_path = folder / "data/control.sqlite"
        server_config, monitor_config = folder / "frps.toml", folder / "frp-plus-overview.toml"
        agent_plus = tomllib.loads((folder / "frp-plus-agent.toml").read_text())
        token = agent_plus["token"]
        frp_token = tomllib.loads(server_config.read_text())["auth"]["token"]
        private_note, private_client_id = "private-smoke-note", "private-smoke-client"
        hidden = (token, frp_token, private_note, private_client_id, LOOPBACK, "private-smoke-echo")

        def update(sql, parameters=()):
            with closing(sqlite3.connect(database_path)) as database, database:
                database.execute(sql, parameters)

        # The prepared row has no plan period yet, and the first read of such a row
        # starts one from zero. Give it a running period so the calibration stays.
        now = int(time.time() * 1000)
        update("UPDATE nodes SET private_note=?,traffic_adjustment_bytes=?,traffic_quota_bytes=?,"
               "traffic_period_start_at_ms=?,traffic_period_end_at_ms=? WHERE id=1",
               (private_note, "161061273600", "1099511627776", now - 3600000, now + 86400000))
        telemetry_bridge, frp_bridge = Bridge(monitor_port), Bridge(control_port)
        for bridge in (telemetry_bridge, frp_bridge):
            bridge.start()
            stack.callback(bridge.stop)
        replace_private(server_config, f'allowPorts = [{{single={remote_port}}}]\n' + server_config.read_text())
        base_agent = (folder / "frpc.toml").read_text().replace('clientID = "local-demo"', f'clientID = "{private_client_id}"')

        def telemetry_config(name, bearer):
            path = folder / name
            text = (folder / "frp-plus-agent.toml").read_text().replace(token, bearer)
            write_private(path, text.replace(f':{monitor_port}/agent/v1/ws', f':{telemetry_bridge.port}/agent/v1/ws'))
            return path

        plus_config = telemetry_config("telemetry.toml", token)

        def agent_config(name, port, proxy=False):
            path = folder / name
            text = base_agent.replace(f'serverPort = {control_port}\n', f'serverPort = {port}\n')
            if proxy:
                text += f'\n[[proxies]]\nname = "private-smoke-echo"\ntype = "tcp"\nlocalIP = "{LOOPBACK}"\nlocalPort = {echo_port}\nremotePort = {remote_port}\n'
            write_private(path, text)
            verify(agent, path, "monitor agent configuration", timeout, plus_config)
            return path

        failed_config = agent_config("frpc-unavailable.toml", refused_port)
        empty_config = agent_config("frpc-empty.toml", frp_bridge.port)
        client_config = agent_config("frpc-tunnel.toml", frp_bridge.port, True)
        verify(original_frps, server_config, "frps configuration", timeout)
        verify(overview, monitor_config, "overview configuration", timeout)
        control_socket.close()
        monitor_socket.close()
        api = PublicAPI(monitor_port, folder / "data/local.crt")

        def launch_server():
            instance = stack.enter_context(child("overview", [str(overview), "-c", str(monitor_config)], folder))
            wait_for("overview listener", lambda: port_open(monitor_port), (instance,), timeout)
            return instance

        def online():
            node = api.node()
            return node["session"] == "online" and node["freshness"] == "fresh"

        def offline():
            return api.node()["session"] == "offline"

        def launch_agent(server):
            instance = stack.enter_context(child("agent", [str(agent), *arguments(client_config, plus_config)], folder))
            wait_for("FRP tunnel", lambda: echo_matches(remote_port), (frps, server, instance), timeout)
            wait_for("fresh monitoring", online, (frps, server, instance), timeout)
            return instance

        frps = stack.enter_context(child("frps", [str(original_frps), "-c", str(server_config)], folder))
        wait_for("frps listener", lambda: port_open(control_port), (frps,), timeout)
        server = launch_server()
        node = api.node()
        if node["id"] != "1" or node["region"] != {"id": "local", "name": "本机"} or node["session"] != "waiting" or node.get("billing") is not None:
            raise SmokeFailure("new numeric node or public billing policy mismatch")
        if node.get("traffic_plan", {}).get("used_bytes") != "161061273600" or "traffic_today" not in node:
            raise SmokeFailure("current traffic requires persisted calibration without history")
        untrusted = http.client.HTTPSConnection(LOOPBACK, monitor_port, timeout=3)
        try:
            try:
                untrusted.request("GET", "/api/public/v1/nodes")
                untrusted.getresponse()
            except ssl.SSLCertVerificationError:
                pass
            else:
                raise SmokeFailure("untrusted monitoring TLS certificate was accepted")
        finally:
            untrusted.close()
        upgrade = {"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "c21va2UtdGVzdC1ub25jZQ=="}
        for bearer in (None, secrets.token_urlsafe(32)):
            headers = upgrade | ({"Authorization": "Bearer " + bearer} if bearer else {})
            if api.get("/agent/v1/ws", headers)[0] != 401:
                raise SmokeFailure("missing or invalid node credential was accepted")
        status, _, body = api.get("/api/admin/v1/auth")
        if status != 200 or json.loads(body) != {"provider": "github", "enabled": False}:
            raise SmokeFailure("unconfigured GitHub login must be explicit")
        for path in ("/node/1", "/src/node-settings.mjs", "/admin/"):
            if api.get(path)[0] != 200:
                raise SmokeFailure("public or administrator shell is unavailable")
        for path in ("/node/01", "/README.md", "/handler.go", "/.env", "/assets/", "/src/", "/api/admin/v1/login"):
            if api.get(path)[0] != 404:
                raise SmokeFailure("invalid route or private resource is exposed")
        if api.get("/api/admin/v1/session")[0] not in (401, 404):
            raise SmokeFailure("administrator session accessible anonymously")
        status, headers, body = api.get("/")
        if status != 200 or b"/src/app.mjs" not in body or "script-src 'self'" not in headers.get("Content-Security-Policy", ""):
            raise SmokeFailure("embedded public page or CSP is missing")
        print("PASS monitor: numeric node, private TLS, GitHub-only login and static/public access rules", flush=True)

        with child("FRP unavailable agent", [str(agent), *arguments(failed_config, plus_config)], folder) as failed:
            wait_for("monitoring before first FRP login", online, (server, failed), timeout)
        # Each short-lived agent must be seen leaving, so the next "online" is
        # the next agent's own session and not the previous one's.
        wait_for("monitoring ends with the agent", offline, (server,), timeout)
        with child("no-proxy agent", [str(agent), *arguments(empty_config, plus_config)], folder) as empty:
            wait_for("monitoring without proxies", online, (server, empty), timeout)
        wait_for("monitoring ends with the agent", offline, (server,), timeout)
        remote_socket.close()
        client = launch_agent(server)
        for payload in (api.snapshot(), api.event(), api.history()):
            assert_redacted(payload, hidden)
        initial = api.history()
        if initial["storage"]["state"] != ("ready" if history else "disabled"):
            raise SmokeFailure("optional history state mismatch")
        if not history and (folder / "data/history").exists():
            raise SmokeFailure("disabled history created a TSDB directory")
        # Linux automatic-interface samples establish a durable baseline; macOS
        # intentionally exposes unsupported network fields.
        if api.node().get("metrics", {}).get("net_rx_total", {}).get("quality") == "ok":
            def baseline():
                with closing(sqlite3.connect(database_path.as_uri() + "?mode=ro", uri=True)) as database:
                    row = database.execute("SELECT counter_interface,counter_rx_bytes FROM nodes WHERE id=1").fetchone()
                    return row is not None and row[0] == "" and row[1] is not None
            wait_for("automatic-interface counter baseline", baseline, (frps, server, client), timeout)

        def frp_connected():
            with closing(sqlite3.connect(database_path.as_uri() + "?mode=ro", uri=True)) as database:
                return database.execute("SELECT online FROM node_events WHERE node_id=1 AND kind='frp' ORDER BY event_id DESC LIMIT 1").fetchone() == (1,)
        wait_for("reported FRP session", frp_connected, (frps, server, client), timeout)
        frp_bridge.stop()
        wait_for("FRP tunnel down", lambda: not echo_matches(remote_port), (frps, server, client), timeout)
        # Monitoring carries on by itself: the node tells that its frpc is cut off.
        wait_for("reported FRP disconnect", lambda: online() and not frp_connected(), (frps, server, client), timeout)
        frp_bridge.start()
        wait_for("FRP reconnect", lambda: echo_matches(remote_port) and frp_connected(), (frps, server, client), timeout)
        telemetry_bridge.stop()
        wait_for("independent monitoring disconnect", offline, (frps, server, client), timeout)
        exercise_tunnel(1, remote_port, (frps, server, client))
        wait_for("stale monitoring", lambda: api.node()["freshness"] == "stale", (frps, server, client), max(timeout, 15))
        telemetry_bridge.start()
        wait_for("monitoring reconnect", online, (frps, server, client), timeout)
        exercise_tunnel(1, remote_port, (frps, server, client))
        print("PASS monitor: independent FRP/monitor disconnect, staleness and reconnect preserve the other service", flush=True)

        # The overview is no part of the forwarding path: tunnels outlive it.
        stop_cleanly(server)
        exercise_tunnel(2, remote_port, (frps, client))
        with closing(sqlite3.connect(database_path)) as database:
            if database.execute("PRAGMA integrity_check").fetchone() != ("ok",):
                raise SmokeFailure("control database integrity failure")
            if database.execute("SELECT traffic_adjustment_bytes FROM nodes WHERE id=1").fetchone() != ("161061273600",):
                raise SmokeFailure("shutdown lost manual quota calibration")
        # Without its agent the node has nothing to report after the restart.
        stop_cleanly(client)
        server = launch_server()
        if api.node()["session"] != "waiting" or api.node()["metrics"] is not None or int(api.node()["traffic_plan"]["used_bytes"]) < 161061273600:
            raise SmokeFailure("restart fabricated live state or lost persisted quota usage")
        if history and not any(point["samples"] for point in api.history()["points"]):
            raise SmokeFailure("graceful restart lost host history")
        print("PASS monitor: tunnels outlive the overview; calibration and optional host history survive its restart", flush=True)

        client = launch_agent(server)
        rotated = secrets.token_urlsafe(32)
        update("UPDATE nodes SET token_sha256=?,config_revision=config_revision+1 WHERE id=1", (hashlib.sha256(rotated.encode()).hexdigest(),))
        wait_for("rotation closes old monitoring session", lambda: api.node()["session"] == "waiting", (frps, server, client), timeout)
        if api.get("/agent/v1/ws", upgrade | {"Authorization": "Bearer " + token})[0] != 401:
            raise SmokeFailure("rotated credential remains authorized")
        exercise_tunnel(1, remote_port, (frps, server, client))
        stop_cleanly(client)
        plus_config = telemetry_config("telemetry-rotated.toml", rotated)
        client = launch_agent(server)
        assert_redacted(api.snapshot(), hidden + (rotated,))
        print("PASS monitor: SQLite credential rotation revokes old monitoring access while FRP continues", flush=True)

        # A machine that holds the installation key registers itself, the way the
        # install script does, and its own token then opens a session for the new node.
        key = secrets.token_urlsafe(32)
        update("INSERT INTO enrollment(region,token_sha256,created_at_ms) VALUES('local',?,?)", (hashlib.sha256(key.encode()).hexdigest(), now))
        answer = {}

        def register():
            connection = api.connection()
            try:
                connection.request("POST", "/agent/v1/enroll", urlencode({"name": "Smoke registered node"}),
                                   {"Authorization": "Bearer " + key, "Content-Type": "application/x-www-form-urlencoded"})
                response = connection.getresponse()
                lines = response.read(65536).decode().splitlines()
            finally:
                connection.close()
            # 401 until the monitor has read the new key from its database.
            if response.status == 201:
                answer.update(line.split("=", 1) for line in lines)
            elif response.status != 401:
                raise SmokeFailure("registration with the installation key failed")
            return bool(answer)

        wait_for("installation key registers a node", register, (frps, server, client), timeout)
        if (answer != {"id": "2", "token": answer.get("token"), "client_id": "node-2", "frp_addr": LOOPBACK, "frp_port": str(control_port),
                       "frp_token": frp_token}
                or not re.fullmatch(r"[A-Za-z0-9_-]{43}", answer["token"])):
            raise SmokeFailure("registration answer does not carry the node's own token and the FRP access")
        registered_plus = telemetry_config("telemetry-registered.toml", answer["token"])
        registered_config = folder / "frpc-registered.toml"
        write_private(registered_config, base_agent.replace(f'clientID = "{private_client_id}"', f'clientID = "{answer["client_id"]}"')
                      .replace(f'serverPort = {control_port}\n', f'serverPort = {frp_bridge.port}\n'))
        verify(agent, registered_config, "registered agent configuration", timeout, registered_plus)

        def registered_session():
            return {node["id"]: node["session"] for node in api.snapshot()["nodes"]}.get("2")

        with child("registered agent", [str(agent), *arguments(registered_config, registered_plus)], folder) as registered:
            wait_for("registered node comes online", lambda: registered_session() == "online", (server, client, registered), timeout)
        assert_redacted(api.snapshot(), hidden + (rotated, key, answer["token"]))
        update("DELETE FROM nodes WHERE id=2")
        wait_for("removed registered node disappears", lambda: registered_session() is None, (frps, server, client), timeout)
        print("PASS monitor: the installation key registers a node whose own token opens its session", flush=True)

        # Only optional TSDB initialization may degrade. A control DB failure is
        # covered separately because that database is mandatory.
        stop_cleanly(server)
        exercise_tunnel(1, remote_port, (frps, client))
        stop_cleanly(client)
        broken = folder / "data/invalid-history"
        write_private(broken, "not a directory\n")
        replace_private(monitor_config, re.sub(r'^historyDataPath = .*$', f'historyDataPath = {json.dumps(str(broken))}', monitor_config.read_text(), flags=re.MULTILINE))
        server = launch_server()
        client = launch_agent(server)
        if api.history()["storage"]["state"] != "degraded":
            raise SmokeFailure("unavailable optional history did not expose degraded state")
        exercise_tunnel(1, remote_port, (frps, server, client))
        assert_redacted(api.history(), hidden + (rotated, str(broken)))
        if api.get("/api/public/v1/nodes/1/history?window=invalid")[0] != 400:
            raise SmokeFailure("unbounded history window was accepted")
        update("DELETE FROM nodes WHERE id=1")
        wait_for("revoked node disappears", lambda: api.snapshot()["nodes"] == [], (frps, server, client), timeout)
        if api.get("/api/public/v1/nodes/1/history?window=1h")[0] != 404:
            raise SmokeFailure("revoked node history remains public")
        exercise_tunnel(1, remote_port, (frps, server, client))
        stop_cleanly(client, server)
        server = launch_server()
        if api.snapshot()["nodes"] != []:
            raise SmokeFailure("revoked node reappeared after restart")
        stop_cleanly(server, frps)
        print(f"PASS monitor: optional-history failure and node revocation preserve FRP; history {'enabled' if history else 'disabled'} acceptance complete", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--agent", type=Path, required=True)
    parser.add_argument("--frps", type=Path, required=True, help="original frps")
    parser.add_argument("--overview", type=Path, required=True)
    parser.add_argument("--timeout", type=positive_timeout, default=30)
    parser.add_argument("--history", action="store_true", help="also verify embedded TSDB host persistence")
    args = parser.parse_args()
    for binary in (args.agent, args.frps, args.overview):
        if not binary.is_file() or not os.access(binary, os.X_OK):
            parser.error("agent, frps and overview must be executable binaries for this host")
    for sig in (signal.SIGTERM, signal.SIGINT):
        signal.signal(sig, interrupted)
    try:
        run(args.agent.resolve(), args.frps.resolve(), args.overview.resolve(), args.timeout, args.history)
    except KeyboardInterrupt:
        print("FAIL monitor: interrupted; test processes cleaned up", file=sys.stderr)
        return 130
    except (SmokeFailure, OSError, ValueError, sqlite3.Error, http.client.HTTPException) as exc:
        print(f"FAIL monitor: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
