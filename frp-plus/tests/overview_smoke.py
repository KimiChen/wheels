#!/usr/bin/env python3
"""Three independent TLS monitors, three agents and one read-only Overview.

Only loopback is used. All credentials, certificates and databases are temporary.
"""
from __future__ import annotations

import argparse
from contextlib import ExitStack, closing
import http.client
import json
from pathlib import Path
import signal
import sqlite3
import subprocess
import sys
import tempfile
import tomllib

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import local
from smoke import (LOOPBACK, PublicAPI, SmokeFailure, arguments, assert_redacted, child, interrupted,
                   port_open, positive_timeout, reserve_port, verify, wait_for, write_private)


class OverviewAPI(PublicAPI):
    def __init__(self, port):
        self.port = port

    def connection(self):
        return http.client.HTTPConnection(LOOPBACK, self.port, timeout=3)

    def states(self):
        status, _, raw = self.get("/api/overview/v1/regions")
        if status != 200:
            raise SmokeFailure("cannot read regional status")
        return {entry["id"]: entry["state"] for entry in json.loads(raw)["regions"]}


def run(agent, server, overview, timeout, browser):
    with tempfile.TemporaryDirectory(prefix="frp-plus-regions-") as tmp, ExitStack() as stack:
        root = Path(tmp).resolve()
        sockets = [stack.enter_context(reserve_port()) for _ in range(7)]
        overview_port = sockets[-1].getsockname()[1]
        regions, folders, servers, agents, secrets = [], [], [], [], []
        names = ("香港", "日本", "美国")
        keys = ["1000000001", "2000000001", "3000000001"]

        def launch(index):
            folder = folders[index]
            return stack.enter_context(child("monitor", [str(server), *arguments("frps.toml", "frp-plus.toml")], folder))

        for index, name in enumerate(names):
            number = index + 1
            control, web = sockets[index * 2:index * 2 + 2]
            control_port, web_port = control.getsockname()[1], web.getsockname()[1]
            settings = local.settings(root, {
                "FRP_SERVER_PORT": str(control_port), "FRP_MONITOR_PORT": str(web_port),
                "FRP_MONITOR_HISTORY_DATA_PATH": "history", "FRP_AGENT_NAME": f"Demo-{number}",
            })
            folder = local.initialize(root / str(number), config=settings)
            folders.append(folder)
            path = folder / "frp-plus.toml"
            path.write_text(path.read_text().replace('serverID = "local"', f'serverID = "region-{number}"'))
            private = f"private-note-{number}"
            secrets.extend([private, tomllib.loads((folder / "frp-plus-agent.toml").read_text())["token"],
                            tomllib.loads((folder / "frps.toml").read_text())["auth"]["token"], "local-demo"])
            with closing(sqlite3.connect(folder / "data/control.sqlite")) as db, db:
                # Only the first region fills in billing; a node without any shows none.
                db.execute("UPDATE nodes SET private_note=?,public_note=?,price=?",
                           (private, f"public-{number}", "88 USD" if index == 0 else ""))
            regions.append({"id": number, "name": name, "endpoint": f"https://{LOOPBACK}:{web_port}",
                            "caFile": str(folder / "data/local.crt")})
            control.close()
            web.close()
            monitor = launch(index)
            servers.append(monitor)
            wait_for("regional listeners", lambda: port_open(web_port) and port_open(control_port),
                     (monitor,), timeout)
            agents.append(stack.enter_context(child("agent", [str(agent), *arguments("frpc.toml", "frp-plus-agent.toml")], folder)))
            api = PublicAPI(web_port, folder / "data/local.crt")
            wait_for("regional report", lambda: api.node()["freshness"] == "fresh", (monitor, agents[-1]), timeout)
            if "groups" in api.node():
                raise SmokeFailure("regional monitor supplied a local group")

        path = root / "overview.json"
        write_private(path, json.dumps({"bindPort": overview_port, "pushIntervalSeconds": 1,
                                        "staleAfterSeconds": 5, "regions": regions}))
        verify(overview, path, "overview configuration", timeout)
        sockets[-1].close()
        combined = stack.enter_context(child("overview", [str(overview), "-c", str(path)], root))
        api = OverviewAPI(overview_port)

        def processes():
            return (combined, *servers, *agents)

        def fresh():
            rows = api.snapshot()["nodes"]
            return ([n["id"] for n in rows] == keys and
                    all(n["session"] == "online" and n["freshness"] == "fresh" for n in rows))

        wait_for("overview listener", lambda: port_open(overview_port), processes(), timeout)
        wait_for("all three regions", fresh, processes(), timeout)
        for snapshot in (api.snapshot(), api.event()):
            assert_redacted(snapshot, tuple(secrets))
            if [n["id"] for n in snapshot["nodes"]] != keys:
                raise SmokeFailure("regional IDs collided")
            for index, row in enumerate(snapshot["nodes"]):
                if (row["groups"] != [{"id": str(index+1), "name": names[index]}] or
                        row["public_note"] != f"public-{index+1}" or
                        ("billing" in row) != (index == 0) or "traffic_plan" not in row):
                    raise SmokeFailure("regional public fields or filters differ")
        for key in keys:
            code, _, raw = api.get(f"/api/public/v1/nodes/{key}/history?window=6h")
            if code != 200:
                raise SmokeFailure(f"regional history unavailable ({code})")
            history = json.loads(raw)
            assert_redacted(history, tuple(secrets))
            if (history["node_id"] != key or history["window"] != "6h" or
                    history["storage"]["state"] != "ready"):
                raise SmokeFailure("history routed to an unexpected node")
        for private_path in ("/api/admin/v1/nodes", "/api/admin/v1/frp/history", "/events/admin",
                             "/agent/v1/ws", "/api/public/v1/nodes/1000000002/history"):
            if api.get(private_path)[0] != 404:
                raise SmokeFailure("Overview exposed a private or unknown path")
        if browser:
            helper = Path(__file__).with_name("overview_browser_e2e.mjs")
            subprocess.run([browser, str(helper), f"http://{LOOPBACK}:{overview_port}", regions[0]["endpoint"]],
                           check=True, timeout=max(timeout, 40))
        print("PASS regional filters, distinct IDs, TLS, public fields, history and read-only API", flush=True)

        servers.pop(1).stop()
        wait_for("only the second region stale", lambda: api.states() == {1: "live", 2: "stale", 3: "live"},
                 processes(), timeout)
        rows = api.snapshot()["nodes"]
        if (len(rows) != 3 or rows[1]["session"] != "online" or rows[1]["freshness"] != "stale" or
                "主控失联" not in rows[1]["groups"][0]["name"] or
                any(rows[i]["freshness"] != "fresh" for i in (0, 2))):
            raise SmokeFailure("monitor outage misreported as a node outage")
        servers.insert(1, launch(1))
        wait_for("recovered region", fresh, processes(), timeout)
        print("PASS isolated regional outage, preserved last session and automatic recovery", flush=True)

        # A server restart reads the same database with a private node.
        servers.pop(1).stop()
        with closing(sqlite3.connect(folders[1] / "data/control.sqlite")) as db, db:
            db.execute("UPDATE nodes SET is_public=0")
        servers.insert(1, launch(1))
        wait_for("unpublished second region",
                 lambda: [n["id"] for n in api.snapshot()["nodes"]] == [keys[0], keys[2]],
                 processes(), timeout)
        if api.get(f"/api/public/v1/nodes/{keys[1]}/history")[0] != 404:
            raise SmokeFailure("unpublished history remains visible")
        print("PASS unpublishing removes the node and its history")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("agent", "server", "overview"):
        parser.add_argument("--" + name, required=True, type=Path)
    parser.add_argument("--timeout", type=positive_timeout, default=45)
    parser.add_argument("--browser", metavar="NODE", help="also test public pages with Node and Playwright")
    args = parser.parse_args()
    for sig in (signal.SIGTERM, signal.SIGINT):
        signal.signal(sig, interrupted)
    try:
        run(args.agent.resolve(), args.server.resolve(), args.overview.resolve(), args.timeout, args.browser)
    except KeyboardInterrupt:
        return 130
    except (SmokeFailure, OSError, ValueError, sqlite3.Error, http.client.HTTPException, subprocess.SubprocessError) as exc:
        print(f"FAIL overview: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
