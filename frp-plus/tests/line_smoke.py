#!/usr/bin/env python3
"""A line through frp-plus-agent machines to the original frps.

Every hop uses the same port numbers, so each needs a loopback address of its
own. Linux has enough of them for two hops. macOS has two addresses without
further setup, which leaves room for one hop.
"""
from __future__ import annotations

import argparse
from contextlib import ExitStack
import os
from pathlib import Path
import secrets
import signal
import socket
import socketserver
import subprocess
import sys
import tempfile

from frp_smoke import UDPEcho, is_original, local_server
from smoke import (LOOPBACK, PAYLOAD, SmokeFailure, arguments, child, echo_matches, echo_server, interrupted,
                   positive_timeout, reserve_port, verify, wait_for, write_private)


def addresses() -> list[str]:
    try:
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as probe:
            probe.bind(("127.0.0.2", 0))
        return [LOOPBACK, "127.0.0.2", "127.0.0.3"]
    except OSError:
        return [LOOPBACK, "::1"]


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


def run(agent: Path, server: Path, timeout: float) -> None:
    with tempfile.TemporaryDirectory(prefix="frp-plus-line-") as temporary, ExitStack() as stack:
        root = Path(temporary).resolve()
        root.chmod(0o700)
        *hops, end = addresses()
        reservations = [stack.enter_context(reserve_port()) for _ in range(3)]
        control, public, nowhere = [s.getsockname()[1] for s in reservations]
        tcp_target = stack.enter_context(echo_server())
        udp_target = stack.enter_context(local_server(socketserver.UDPServer, UDPEcho))
        token = secrets.token_hex(32)

        def machine(name: str, extra: str = "", plus: str | None = None) -> list[str]:
            folder = root / name
            folder.mkdir(mode=0o700)
            write_private(folder / "frpc.toml", f'serverAddr = "{end}"\nserverPort = {control}\nloginFailExit = false\n'
                          f'auth.token = "{token}"\nlog.to = "{folder / "log"}"\n' + extra)
            if plus is not None:
                # No monitor listens there: the line does not depend on one.
                write_private(folder / "plus.toml", f'endpoint = "ws://{LOOPBACK}:{nowhere}/agent/v1/ws"\n'
                              f'token = "{secrets.token_urlsafe(32)}"\nallowInsecureLoopback = true\n' + plus)
            files = (folder / "frpc.toml", folder / "plus.toml" if plus is not None else None)
            verify(agent, files[0], f"{name} configuration", timeout, files[1])
            return [str(agent), *arguments(*files)]

        write_private(root / "frps.toml", f'bindAddr = "{end}"\nproxyBindAddr = "{end}"\nbindPort = {control}\nauth.token = "{token}"\n')
        node = machine("node", "".join(
            f'[[proxies]]\nname = "{kind}"\ntype = "{kind}"\nlocalPort = {port}\nremotePort = {public}\n'
            for kind, port in (("tcp", tcp_target), ("udp", udp_target))))
        machines = []
        for index, (listen, target) in enumerate(zip(hops, [*hops[1:], end])):
            # Every hop watches the line, so those behind the first forward the
            # control port of the frps as well.
            ports = f"{control}, {public}" if index else str(public)
            machines.append(machine(f"hop-{index + 1}", plus=f'[[forwards]]\nlisten = "{listen}"\ntarget = "{target}"\nports = [{ports}]\ncheck = {control}\n'))
        for reserved in reservations:
            reserved.close()

        service = stack.enter_context(child("frps", [str(server), "-c", str(root / "frps.toml")], root))
        # From the end to the entry, as the documentation asks for. The order
        # must not matter, though: every part keeps trying.
        relays = [stack.enter_context(child("hop", argv, root)) for argv in machines]
        target = stack.enter_context(child("node", node, root))
        running = (service, target, *relays)

        def seen(word: str) -> int:
            """How often the first hop has found the line up or down."""
            log = root / "hop-1" / "log"
            return log.read_text(encoding="utf-8").count(f" is {word}") if log.exists() else 0

        def works(what: str, times: int) -> None:
            wait_for(f"TCP {what}", lambda: echo_matches(public), running, timeout)
            wait_for(f"UDP {what}", lambda: datagrams_match(public), running, timeout)
            wait_for(f"line check {what}", lambda: seen("up") == times, running, timeout)

        works("over the line", 1)
        # The hop may have looked before the frps was there.
        before = seen("down")
        service.stop()
        if echo_matches(public):
            raise SmokeFailure("the line works without its frps")
        wait_for("line check without the frps", lambda: seen("down") > before, (target, *relays), timeout)
        service = stack.enter_context(child("frps", [str(server), "-c", str(root / "frps.toml")], root))
        running = (service, target, *relays)
        works("after the frps came back", 2)
        print(f"PASS line of {len(hops)} hop(s): TCP, UDP, line check, loss and return of the frps", flush=True)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--agent", type=Path, required=True)
    parser.add_argument("--server", type=Path, required=True, help="the original frps")
    parser.add_argument("--timeout", type=positive_timeout, default=30.0)
    args = parser.parse_args(argv)
    binaries = [path.resolve() for path in (args.agent, args.server)]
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
