#!/usr/bin/env python3
"""A line through relays to the original frps, with the ports from the overview.

Every hop uses the same port numbers, so each needs a loopback address of its
own. Linux has enough of them for two hops. macOS has two addresses without
further setup, which leaves room for one hop.

The ports are chosen in the control database before the overview starts. That a
change on the admin page reaches a running relay is tested in Go, because only
there an administrator can sign in.
"""
from __future__ import annotations

import argparse
from contextlib import ExitStack, closing
import hashlib
import json
import os
from pathlib import Path
import secrets
import signal
import socket
import socketserver
import sqlite3
import subprocess
import sys
import tempfile

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import local
from frp_smoke import UDPEcho, is_original, local_server
from smoke import (LOOPBACK, PAYLOAD, SmokeFailure, arguments, child, echo_matches, echo_server, interrupted,
                   port_open, positive_timeout, reserve_port, verify, wait_for, write_private)


def addresses() -> list[str]:
    try:
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as probe:
            probe.bind(("127.0.0.2", 0))
        return [LOOPBACK, "127.0.0.2", "127.0.0.3"]
    except OSError:
        return [LOOPBACK, "::1"]


def free_region(hosts: list[str]) -> int:
    """The number of a region whose first port and node port 18 are free on every address."""
    def free(host: str, port: int) -> bool:
        with socket.socket(socket.AF_INET6 if ":" in host else socket.AF_INET, socket.SOCK_STREAM) as probe:
            probe.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            try:
                probe.bind((host, port))
                return True
            except OSError:
                return False
    for number in range(9, 0, -1):
        if all(free(host, 20000 + number * 1000 + use) for host in hosts for use in (0, 18)):
            return number
    raise SmokeFailure("no region has its ports free")


def datagrams_match(port: int) -> bool:
    try:
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as connection:
            connection.settimeout(.5)
            for size in (1, 1200, 1472):
                connection.sendto(PAYLOAD[:size], (LOOPBACK, port))
                if connection.recv(65535) != PAYLOAD[:size]:
                    raise SmokeFailure("the line altered a datagram")
            return True
    except OSError:
        return False


def run(agent: Path, server: Path, overview: Path, timeout: float) -> None:
    with tempfile.TemporaryDirectory(prefix="frp-plus-line-") as temporary, ExitStack() as stack:
        root = Path(temporary).resolve()
        root.chmod(0o700)
        *hops, end = addresses()
        number = free_region([*hops, end])
        control = 20000 + number * 1000
        public = control + 18
        web = stack.enter_context(reserve_port())
        web_port = web.getsockname()[1]
        tcp_target = stack.enter_context(echo_server())
        udp_target = stack.enter_context(local_server(socketserver.UDPServer, UDPEcho))
        token = secrets.token_hex(32)

        folder = local.initialize(root / "overview", config=local.settings(root, {"FRP_MONITOR_PORT": str(web_port)}))
        config, database = folder / "frp-plus-overview.toml", folder / "data/control.sqlite"
        relays = {f"hop-{index}": secrets.token_urlsafe(32) for index in range(1, len(hops) + 1)}
        config.write_text(config.read_text().split("\n[[regions]]")[0]
                          + local.render_region({"id": "end", "number": number, "name": "End", "serverAddr": end, "serverPort": control, "token": token})
                          + '\n[[lines]]\nname = "line"\nregion = "end"\n'
                          + "".join(f'[[lines.hops]]\nnode = {node}\naddr = "{address}"\n' for node, address in enumerate(hops, 1)))
        with closing(sqlite3.connect(database)) as db, db:
            db.execute("DELETE FROM nodes")
            for node, (name, bearer) in enumerate(relays.items(), 1):
                db.execute("INSERT INTO nodes(id,region,name,token_sha256,created_at_ms,updated_at_ms) VALUES(?,'relay',?,?,1,1)",
                           (node, name, hashlib.sha256(bearer.encode()).hexdigest()))
            db.execute("INSERT INTO forwards(line,port) VALUES('line',?)", (public,))
        verify(overview, config, "overview configuration", timeout)

        def relay(name: str, bearer: str, listen: str) -> list[str]:
            place = root / name
            place.mkdir(mode=0o700)
            write_private(place / "plus.toml", f'endpoint = "wss://{LOOPBACK}:{web_port}/agent/v1/ws"\ntoken = "{bearer}"\n'
                          f'caFile = {json.dumps(str(folder / "data/local.crt"))}\n'
                          f'[forwarding]\nfile = {json.dumps(str(place / "forwards.json"))}\nlisten = "{listen}"\n')
            verify(agent, None, f"{name} configuration", timeout, place / "plus.toml")
            return ["/bin/sh", "-c", 'exec "$@" >"$0"', str(place / "log"), str(agent), "relay", *arguments(None, place / "plus.toml")]

        write_private(root / "frps.toml", f'bindAddr = "{end}"\nproxyBindAddr = "{end}"\nbindPort = {control}\nauth.token = "{token}"\n')
        write_private(root / "frpc.toml", f'serverAddr = "{end}"\nserverPort = {control}\nloginFailExit = false\nauth.token = "{token}"\n' + "".join(
            f'[[proxies]]\nname = "{kind}"\ntype = "{kind}"\nlocalPort = {port}\nremotePort = {public}\n'
            for kind, port in (("tcp", tcp_target), ("udp", udp_target))))
        verify(agent, root / "frpc.toml", "node configuration", timeout)
        machines = [relay(name, bearer, listen) for (name, bearer), listen in zip(relays.items(), hops)]
        web.close()

        service = stack.enter_context(child("frps", [str(server), "-c", str(root / "frps.toml")], root))
        main = stack.enter_context(child("overview", [str(overview), "-c", str(config)], folder))
        wait_for("overview", lambda: port_open(web_port), (main,), timeout)
        relays = [stack.enter_context(child("hop", argv, root)) for argv in machines]
        target = stack.enter_context(child("node", [str(agent), "-c", str(root / "frpc.toml")], root))
        running = (service, target, main, *relays)

        def seen(word: str) -> int:
            """How often the first hop has found the line up or down."""
            log = root / "hop-1" / "log"
            return log.read_text(encoding="utf-8").count(f" is {word}") if log.exists() else 0

        def works(what: str, times: int) -> None:
            wait_for(f"TCP {what}", lambda: echo_matches(public), running, timeout)
            wait_for(f"UDP {what}", lambda: datagrams_match(public), running, timeout)
            wait_for(f"line check {what}", lambda: seen("up") == times, running, timeout)

        works("over the line", 1)
        # Without the overview the relays start again with the list they have.
        for process in (main, *relays):
            process.stop()
        if echo_matches(public):
            raise SmokeFailure("something else answers in place of the line")
        relays = [stack.enter_context(child("hop", argv, root)) for argv in machines]
        running = (service, target, *relays)
        works("without the overview", 1)
        # The hop may have looked before the frps was there.
        before = seen("down")
        service.stop()
        if echo_matches(public):
            raise SmokeFailure("the line works without its frps")
        wait_for("line check without the frps", lambda: seen("down") > before, (target, *relays), timeout)
        service = stack.enter_context(child("frps", [str(server), "-c", str(root / "frps.toml")], root))
        running = (service, target, *relays)
        works("after the frps came back", 2)
        print(f"PASS line of {len(hops)} hop(s): ports from the overview, TCP, UDP, line check, restart without the overview, loss and return of the frps", flush=True)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--agent", type=Path, required=True)
    parser.add_argument("--server", type=Path, required=True, help="the original frps")
    parser.add_argument("--overview", type=Path, required=True)
    parser.add_argument("--timeout", type=positive_timeout, default=30.0)
    args = parser.parse_args(argv)
    binaries = [path.resolve() for path in (args.agent, args.server, args.overview)]
    if not all(binary.is_file() and os.access(binary, os.X_OK) for binary in binaries):
        parser.error("each binary must be an existing native executable")
    if not is_original(binaries[1]):
        raise SmokeFailure("--server must be the original frps")
    run(*binaries, args.timeout)
    return 0


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, interrupted)
    try:
        raise SystemExit(main())
    except KeyboardInterrupt:
        print("FAIL: interrupted; local processes cleaned up", file=sys.stderr)
        raise SystemExit(130)
    except (SmokeFailure, subprocess.TimeoutExpired) as exc:
        print(f"FAIL: {exc}", file=sys.stderr)
        raise SystemExit(1)
