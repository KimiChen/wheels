#!/usr/bin/env python3
"""The shadowsocks plugin of frp-plus-agent with a real client, sslocal of
shadowsocks-rust, through the original frps.

Applications of the client are played by a small SOCKS5 client. All sockets are
on loopback ports, keys and configurations live in private temporary
directories.
"""
from __future__ import annotations

import argparse
import base64
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack
import json
import os
from pathlib import Path
import secrets
import signal
import socket
import socketserver
import struct
import subprocess
import sys
import tempfile

from frp_smoke import UDPEcho, is_original, local_server
from smoke import (LOOPBACK, PAYLOAD, SmokeFailure, child, child_environment, echo_server,
                   interrupted, port_open, positive_timeout, reserve_port, verify, wait_for, write_private)

METHODS = {"2022-blake3-aes-128-gcm": 16, "2022-blake3-aes-256-gcm": 32, "2022-blake3-chacha20-poly1305": 32}
# Several times the largest chunk of the protocol.
STREAM = PAYLOAD * 16


def new_key(method: str) -> str:
    return base64.b64encode(secrets.token_bytes(METHODS[method])).decode()


def socks_address(host: str, port: int) -> bytes:
    try:
        return b"\x01" + socket.inet_aton(host) + struct.pack("!H", port)
    except OSError:
        return b"\x03" + bytes([len(host)]) + host.encode() + struct.pack("!H", port)


def receive(connection: socket.socket, size: int) -> bytes:
    data = bytearray()
    while len(data) < size:
        part = connection.recv(size - len(data))
        if not part:
            raise ConnectionError("closed early")
        data += part
    return bytes(data)


def socks_open(port: int, command: int, address: bytes) -> tuple[socket.socket, int]:
    connection = socket.create_connection((LOOPBACK, port), timeout=3)
    try:
        connection.sendall(b"\x05\x01\x00")
        receive(connection, 2)
        connection.sendall(b"\x05" + bytes([command]) + b"\x00" + address)
        reply = receive(connection, 10)
        if reply[1]:
            raise ConnectionError("refused by the client")
        return connection, struct.unpack("!H", reply[8:])[0]
    except BaseException:
        connection.close()
        raise


def stream_matches(client: int, host: str, port: int) -> bool:
    try:
        connection, _ = socks_open(client, 1, socks_address(host, port))
        with connection, ThreadPoolExecutor(1) as pool:
            sending = pool.submit(connection.sendall, STREAM)
            data = receive(connection, len(STREAM))
            sending.result()
    except OSError:
        return False
    if data != STREAM:
        raise SmokeFailure("the TCP tunnel altered the payload")
    return True


def datagrams_match(client: int, host: str, port: int) -> bool:
    try:
        control, relay = socks_open(client, 3, socks_address("0.0.0.0", 0))
        with control, socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as connection:
            connection.settimeout(1)
            for size in (1, 1200, 1400):
                payload = PAYLOAD[:size]
                connection.sendto(b"\0\0\0" + socks_address(host, port) + payload, (LOOPBACK, relay))
                data = connection.recv(65535)
                # The answer names the address it came from, also for a request by name.
                if data != b"\0\0\0" + socks_address(LOOPBACK, port) + payload:
                    raise SmokeFailure("the UDP tunnel altered a datagram or its source")
    except OSError:
        return False
    return True


def egress_options() -> dict[str, tuple[str, bool]]:
    """Options of the plugin, and whether the IPv4 targets of this test can be reached with them."""
    device = "lo0" if sys.platform == "darwin" else "lo"
    return {"": ("", True), "IPv4 of the loopback device": (f'interface = "{device}"\nipVersion = 4\n', True),
            "IPv6 only": ("ipVersion = 6\n", False), "a missing device": ('interface = "missing0"\n', False)}


def run_egress(agent: Path, server: Path, client: Path, timeout: float) -> None:
    """One tunnel for each way out. All share a node, a client each looks at one."""
    method = "2022-blake3-aes-128-gcm"
    with tempfile.TemporaryDirectory(prefix="frp-plus-egress-") as temporary, ExitStack() as stack:
        directory = Path(temporary).resolve()
        directory.chmod(0o700)
        options = egress_options()
        reservations = [stack.enter_context(reserve_port()) for _ in range(1 + 2 * len(options))]
        control, *ports = [s.getsockname()[1] for s in reservations]
        tcp_target = stack.enter_context(echo_server())
        udp_target = stack.enter_context(local_server(socketserver.UDPServer, UDPEcho))
        key = new_key(method)
        text, clients = f'serverAddr = "{LOOPBACK}"\nserverPort = {control}\nloginFailExit = false\n', []
        for index, (name, (extra, reachable)) in enumerate(options.items()):
            remote, local = ports[2 * index:2 * index + 2]
            for kind in ("tcp", "udp"):
                text += (f'\n[[proxies]]\nname = "ss-{index}-{kind}"\ntype = "{kind}"\nremotePort = {remote}\n[proxies.plugin]\n'
                         f'type = "shadowsocks"\nmethod = "{method}"\npassword = "{key}"\n{extra}')
            write_private(directory / f"client-{index}.json", json.dumps({
                "server": LOOPBACK, "server_port": remote, "method": method, "password": key,
                "local_address": LOOPBACK, "local_port": local, "mode": "tcp_and_udp"}))
            clients.append((name, local, reachable))
        write_private(directory / "frps.toml", f'bindAddr = "{LOOPBACK}"\nproxyBindAddr = "{LOOPBACK}"\nbindPort = {control}\n')
        write_private(directory / "frpc.toml", text)
        verify(agent, directory / "frpc.toml", "agent configuration", timeout)
        for reserved in reservations:
            reserved.close()
        service = stack.enter_context(child("frps", [str(server), "-c", str(directory / "frps.toml")], directory))
        wait_for("FRP control listener", lambda: port_open(control), (service,), timeout)
        node = stack.enter_context(child("agent", [str(agent), "-c", str(directory / "frpc.toml")], directory))
        processes = (service, node, *[stack.enter_context(child("sslocal", [str(client), "-c", str(directory / f"client-{i}.json")], directory))
                                      for i in range(len(clients))])
        for name, local, reachable in clients:
            if reachable:
                wait_for(f"TCP through {name or 'the system'}", lambda: stream_matches(local, LOOPBACK, tcp_target), processes, timeout)
                wait_for(f"UDP through {name or 'the system'}", lambda: datagrams_match(local, LOOPBACK, udp_target), processes, timeout)
        # By now all tunnels are up, they came from one file.
        for name, local, reachable in clients:
            if not reachable and (stream_matches(local, LOOPBACK, tcp_target) or datagrams_match(local, LOOPBACK, udp_target)):
                raise SmokeFailure(f"a tunnel with {name} took another way out")
        print("PASS ways out: system, IPv4 of a device, IPv6 only, a device that is not there", flush=True)


def run(agent: Path, server: Path, client: Path, method: str, wire: str, timeout: float) -> None:
    with tempfile.TemporaryDirectory(prefix="frp-plus-shadowsocks-") as temporary, ExitStack() as stack:
        directory = Path(temporary).resolve()
        directory.chmod(0o700)
        reservations = [stack.enter_context(reserve_port()) for _ in range(5)]
        control, remote, admin, local, other = [s.getsockname()[1] for s in reservations]
        tcp_target = stack.enter_context(echo_server())
        udp_target = stack.enter_context(local_server(socketserver.UDPServer, UDPEcho))
        token = secrets.token_hex(32)
        server_config, agent_config, log = [directory / name for name in ("frps.toml", "frpc.toml", "frpc.log")]
        write_private(server_config, f'bindAddr = "{LOOPBACK}"\nproxyBindAddr = "{LOOPBACK}"\nbindPort = {control}\nauth.token = "{token}"\n')

        def configure(key: str) -> None:
            # The lowest log level, to see that no key is ever written.
            text = (f'serverAddr = "{LOOPBACK}"\nserverPort = {control}\nauth.token = "{token}"\nloginFailExit = false\n'
                    f'webServer.port = {admin}\ntransport.wireProtocol = "{wire}"\nlog.to = "{log}"\nlog.level = "trace"\n')
            for kind in ("tcp", "udp"):
                text += (f'\n[[proxies]]\nname = "ss-{kind}"\ntype = "{kind}"\nremotePort = {remote}\n[proxies.plugin]\n'
                         f'type = "shadowsocks"\nmethod = "{method}"\npassword = "{key}"\n')
            agent_config.unlink(missing_ok=True)
            write_private(agent_config, text)

        def reload() -> bool:
            return subprocess.run([str(agent), "reload", "-c", str(agent_config)], env=child_environment(), stdin=subprocess.DEVNULL,
                                  stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=timeout, check=False).returncode == 0

        def connect(port: int, key: str):
            path = directory / f"client-{port}.json"
            write_private(path, json.dumps({"server": LOOPBACK, "server_port": remote, "method": method, "password": key,
                                            "local_address": LOOPBACK, "local_port": port, "mode": "tcp_and_udp"}))
            return stack.enter_context(child("sslocal", [str(client), "-c", str(path)], directory))

        first, second = new_key(method), new_key(method)
        configure(first)
        verify(agent, agent_config, "agent configuration", timeout)
        for reserved in reservations:
            reserved.close()
        service = stack.enter_context(child("frps", [str(server), "-c", str(server_config)], directory))
        wait_for("FRP control listener", lambda: port_open(control), (service,), timeout)
        node = stack.enter_context(child("agent", [str(agent), "-c", str(agent_config)], directory))
        processes = (service, node, connect(local, first), connect(other, second))

        def works(port: int) -> None:
            for host in (LOOPBACK, "localhost"):
                wait_for(f"TCP to {host}", lambda: stream_matches(port, host, tcp_target), processes, timeout)
                wait_for(f"UDP to {host}", lambda: datagrams_match(port, host, udp_target), processes, timeout)

        def refused(port: int) -> None:
            if stream_matches(port, LOOPBACK, tcp_target) or datagrams_match(port, LOOPBACK, udp_target):
                raise SmokeFailure("a client with another key gets through")

        works(local)
        refused(other)
        # A key of the wrong length changes nothing, a good one takes over.
        configure(first[4:])
        if reload():
            raise SmokeFailure("the agent accepted a bad key")
        works(local)
        configure(second)
        if not reload():
            raise SmokeFailure("the agent refused to change the key")
        works(other)
        refused(local)
        text = log.read_text(encoding="utf-8")
        if "proxy added" not in text or first in text or second in text:
            raise SmokeFailure("the log of the agent is empty or holds a key")
        print(f"PASS {method} {wire}: TCP and UDP by address and name, wrong key, key change", flush=True)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--agent", type=Path, required=True)
    parser.add_argument("--server", type=Path, required=True, help="the original frps")
    parser.add_argument("--client", type=Path, required=True, help="sslocal of shadowsocks-rust")
    parser.add_argument("--timeout", type=positive_timeout, default=20.0)
    args = parser.parse_args(argv)
    binaries = [path.resolve() for path in (args.agent, args.server, args.client)]
    if not all(binary.is_file() and os.access(binary, os.X_OK) for binary in binaries):
        parser.error("each binary must be an existing native executable")
    if not is_original(binaries[1]):
        raise SmokeFailure("--server must be the original frps")
    # The runs share nothing and mostly wait.
    with ThreadPoolExecutor(3) as pool:
        runs = [pool.submit(run, *binaries, method, wire, args.timeout) for wire in ("v1", "v2") for method in METHODS]
        for result in [pool.submit(run_egress, *binaries, args.timeout), *runs]:
            result.result()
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
