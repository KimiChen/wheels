#!/usr/bin/env python3
"""Three original frps, one overview, a node in every region and a relay.

The nodes register over HTTP with the installation key of their region, the way
the install script does. Only loopback is used; all credentials, certificates
and databases are temporary.
"""
from __future__ import annotations

import argparse
from contextlib import ExitStack, closing
import hashlib
import http.client
import json
import os
from pathlib import Path
import secrets
import signal
import sqlite3
import sys
import tempfile
import time
from urllib.parse import urlencode

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import local
from smoke import (LOOPBACK, PublicAPI, SmokeFailure, arguments, assert_redacted, child, echo_matches, echo_server,
                   interrupted, port_open, positive_timeout, reserve_port, verify, wait_for, write_private)

NAMES = {"hk": "香港", "tyo": "东京", "sea": "西雅图"}


def run(agent, original_frps, overview, timeout):
    with tempfile.TemporaryDirectory(prefix="frp-plus-regions-") as temporary, ExitStack() as stack:
        root = Path(temporary).resolve()
        echo_port = stack.enter_context(echo_server())
        sockets = {region: [stack.enter_context(reserve_port()) for _ in range(2)] for region in NAMES}
        web = stack.enter_context(reserve_port())
        web_port = web.getsockname()[1]
        control = {region: pair[0].getsockname()[1] for region, pair in sockets.items()}
        remote = {region: pair[1].getsockname()[1] for region, pair in sockets.items()}
        tokens = {region: secrets.token_hex(32) for region in NAMES}
        keys = {region: secrets.token_urlsafe(32) for region in (*NAMES, "relay")}

        # The demo supplies a certificate and the overview's own settings; the
        # regions are the ones of this test.
        folder = local.initialize(root / "overview", config=local.settings(root, {"FRP_MONITOR_PORT": str(web_port)}))
        config, database = folder / "frp-plus-overview.toml", folder / "data/control.sqlite"
        text = config.read_text().split("\n[[regions]]")[0].replace("reportIntervalSeconds = 5", "reportIntervalSeconds = 1")
        config.write_text(text + "".join(local.render_region({"id": region, "number": number, "name": name, "serverAddr": LOOPBACK, "serverPort": control[region],
                                                              "token": tokens[region]}) for number, (region, name) in enumerate(NAMES.items(), 1)))
        with closing(sqlite3.connect(database)) as db, db:
            db.execute("DELETE FROM nodes")
            for region, key in keys.items():
                db.execute("INSERT INTO enrollment VALUES(?,?,?)", (region, hashlib.sha256(key.encode()).hexdigest(), 1))
        verify(overview, config, "overview configuration", timeout)

        def launch_frps(region):
            service = stack.enter_context(child(f"frps {region}", [str(original_frps), "-c", str(root / f"frps-{region}.toml")], root))
            wait_for(f"frps {region}", lambda: port_open(control[region]), (service,), timeout)
            return service

        def launch_overview():
            service = stack.enter_context(child("overview", [str(overview), "-c", str(config)], folder))
            wait_for("overview", lambda: port_open(web_port), (service,), timeout)
            return service

        frps = {}
        for region in NAMES:
            write_private(root / f"frps-{region}.toml", f'bindAddr = "{LOOPBACK}"\nproxyBindAddr = "{LOOPBACK}"\nbindPort = {control[region]}\n'
                          + local.render_auth(tokens[region]))
            for reserved in sockets[region]:
                reserved.close()
            frps[region] = launch_frps(region)
        web.close()
        main = launch_overview()
        api = PublicAPI(web_port, folder / "data/local.crt")

        def enroll(region):
            connection = api.connection()
            try:
                connection.request("POST", "/agent/v1/enroll", urlencode({"name": "Node " + region}),
                                   {"Authorization": "Bearer " + keys[region], "Content-Type": "application/x-www-form-urlencoded"})
                response = connection.getresponse()
                answer = dict(line.split("=", 1) for line in response.read(65536).decode().splitlines())
            finally:
                connection.close()
            if response.status != 201:
                raise SmokeFailure("a registration was refused")
            node_tokens[region] = answer["token"]
            return answer

        def write_plus(region):
            plus = root / f"agent-{region}.toml"
            write_private(plus, f'endpoint = "wss://{LOOPBACK}:{web_port}/agent/v1/ws"\ntoken = "{node_tokens[region]}"\n'
                          f'caFile = {json.dumps(str(folder / "data/local.crt"))}\n')
            return plus

        agents, node_tokens = {}, {}
        for region in NAMES:
            answer = enroll(region)
            if (answer["frp_port"], answer["frp_token"]) != (str(control[region]), tokens[region]):
                raise SmokeFailure("a registration does not lead to the frps of its region")
            native, plus = root / f"frpc-{region}.toml", write_plus(region)
            write_private(native, f'serverAddr = "{answer["frp_addr"]}"\nserverPort = {answer["frp_port"]}\nuser = "{answer["client_id"]}"\nclientID = "{answer["client_id"]}"\n'
                          'loginFailExit = false\n' + local.render_auth(answer["frp_token"])
                          + f'[[proxies]]\nname = "private-echo"\ntype = "tcp"\nlocalPort = {echo_port}\nremotePort = {remote[region]}\n')
            verify(agent, native, "agent configuration", timeout, plus)
            agents[region] = stack.enter_context(child(f"agent {region}", [str(agent), *arguments(native, plus)], root))

        if set(enroll("relay")) != {"id", "token"}:
            raise SmokeFailure("a relay was told about an frps")
        plus = write_plus("relay")
        with plus.open("a") as output:
            output.write(f'[forwarding]\nfile = {json.dumps(str(root / "forwards.json"))}\n')
        verify(agent, None, "relay configuration", timeout, plus)
        agents["relay"] = stack.enter_context(child("relay", [str(agent), "relay", *arguments(None, plus)], root))

        def processes(*without):
            return tuple(process for process in (main, *frps.values(), *agents.values()) if process not in without)

        def rows():
            return api.snapshot()["nodes"]

        def fresh():
            return [node["region"]["id"] for node in rows()] == list(NAMES) and all(node["session"] == "online" and node["freshness"] == "fresh" for node in rows())

        def forwarding():
            return all(echo_matches(port) for port in remote.values())

        def last(kind, region):
            with closing(sqlite3.connect(database.as_uri() + "?mode=ro", uri=True)) as db:
                row = db.execute("SELECT online FROM node_events JOIN nodes ON nodes.id=node_id WHERE region=? AND kind=? ORDER BY event_id DESC LIMIT 1", (region, kind)).fetchone()
                return None if row is None else row[0]

        def last_frp(region):
            return last("frp", region)

        wait_for("all nodes and tunnels", lambda: fresh() and forwarding(), processes(), timeout)
        wait_for("reported frps sessions", lambda: all(last_frp(region) == 1 for region in NAMES), processes(), timeout)
        # The public list holds the three nodes alone.
        wait_for("the relay", lambda: last("node", "relay") == 1, processes(), timeout)
        for snapshot in (api.snapshot(), api.event()):
            assert_redacted(snapshot, (*tokens.values(), *keys.values(), *node_tokens.values(), "private-echo", LOOPBACK, "node-1"))
            if [node["region"] for node in snapshot["nodes"]] != [{"id": region, "name": name} for region, name in NAMES.items()] or len({node["id"] for node in snapshot["nodes"]}) != 3:
                raise SmokeFailure("nodes are not told apart by region")
        print("PASS regions: three original frps, registration by region, tunnels and private fields", flush=True)

        # One region down: its tunnel stops, its machine is still watched.
        down = frps["tyo"]
        down.stop()
        wait_for("the overview learns of the lost frps", lambda: last_frp("tyo") == 0, processes(down), timeout)
        if echo_matches(remote["tyo"]) or not fresh() or last_frp("hk") != 1 or not all(echo_matches(remote[region]) for region in ("hk", "sea")):
            raise SmokeFailure("an frps outage reached further than its region")
        frps["tyo"] = launch_frps("tyo")
        wait_for("the region is back", lambda: forwarding() and last_frp("tyo") == 1, processes(), timeout)
        print("PASS regions: an frps outage stays in its region and is told apart from a lost machine", flush=True)

        # The overview down: every tunnel goes on, also for new connections, and
        # the nodes come back by themselves.
        main.stop()
        until = time.monotonic() + 4
        while time.monotonic() < until:
            if not forwarding():
                raise SmokeFailure("a tunnel depends on the overview")
            time.sleep(.1)
        main = launch_overview()
        wait_for("nodes return to the overview", fresh, processes(), max(timeout, 45))
        wait_for("the relay returns to the overview", lambda: last("node", "relay") == 1, processes(), max(timeout, 45))
        if last_frp("relay") is not None:
            raise SmokeFailure("a relay was taken for a node without its frps")
        if not forwarding() or any(last_frp(region) != 1 for region in NAMES):
            raise SmokeFailure("the restart of the overview was taken for an event of the nodes")
        for process in processes():
            process.stop()
            if process.forced_stop:
                raise SmokeFailure("a process required a forced shutdown")
        print("PASS regions: tunnels do not depend on the overview and the nodes return to it", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("agent", "frps", "overview"):
        parser.add_argument("--" + name, required=True, type=Path)
    parser.add_argument("--timeout", type=positive_timeout, default=30)
    args = parser.parse_args()
    for binary in (args.agent, args.frps, args.overview):
        if not binary.is_file() or not os.access(binary, os.X_OK):
            parser.error("agent, frps and overview must be executable binaries for this host")
    for sig in (signal.SIGTERM, signal.SIGINT):
        signal.signal(sig, interrupted)
    try:
        run(args.agent.resolve(), args.frps.resolve(), args.overview.resolve(), args.timeout)
    except KeyboardInterrupt:
        return 130
    except (SmokeFailure, OSError, ValueError, KeyError, sqlite3.Error, http.client.HTTPException) as exc:
        print(f"FAIL regions: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
