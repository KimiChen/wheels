#!/usr/bin/env python3
"""Linux native address discovery acceptance with disposable verified TLS.

Real Agent/frps and TCP payloads; the WSS peer only captures authenticated
telemetry. HTTPS answers are controlled loopback fixtures, never real egress
observations. SSL_CERT_FILE is restricted to disposable child processes.
"""
from __future__ import annotations

import argparse
import base64
from contextlib import ExitStack
import copy
import hashlib
import hmac
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import secrets
import signal
import socket
import ssl
import subprocess
import sys
import tempfile
import threading

from frp_transport_smoke import require_payload
from smoke import (Child, LOOPBACK, SmokeFailure, child_environment, echo_matches,
                   echo_server, interrupted, positive_timeout, reserve_port,
                   wait_for, write_private)

CAPABILITY = "network.addresses.v1"
ANSWERS = {4: "8.8.8.8", 6: "2606:4700:4700::1111"}


MAX_FRAME = 256 * 1024
MAX_HEADER = 16384


def ws_frame(payload: bytes, opcode: int = 1) -> bytes:
    if len(payload) > MAX_FRAME or (opcode >= 8 and len(payload) > 125):
        raise SmokeFailure("controller outbound frame exceeded limit")
    prefix = bytes([128 | opcode])
    if len(payload) < 126:
        return prefix + bytes([len(payload)]) + payload
    if len(payload) < 65536:
        return prefix + b"\x7e" + len(payload).to_bytes(2, "big") + payload
    return prefix + b"\x7f" + len(payload).to_bytes(8, "big") + payload


class ControlFrames:
    """Bounded masked-client parser, including fragments and immediate ping/pong."""

    def __init__(self, observe, control):
        self.observe, self.control = observe, control
        self.buffer = bytearray()
        self.fragment = None

    def feed(self, chunk: bytes) -> None:
        # The socket reads at most 64 KiB; also bound direct/test callers.
        if len(chunk) > MAX_FRAME + 14 or len(self.buffer) + len(chunk) > 2 * MAX_FRAME + 28:
            raise SmokeFailure("controller receive buffer exceeded limit")
        self.buffer.extend(chunk)
        while len(self.buffer) >= 2:
            first, second = self.buffer[:2]
            opcode, final = first & 15, bool(first & 128)
            if first & 112 or not second & 128 or opcode not in (0, 1, 8, 9, 10):
                raise SmokeFailure("controller received invalid WebSocket framing")
            length, offset = second & 127, 2
            extra = 2 if length == 126 else 8 if length == 127 else 0
            if len(self.buffer) < offset + extra:
                return
            if extra:
                length = int.from_bytes(self.buffer[offset:offset + extra], "big")
                offset += extra
            if length > MAX_FRAME or (opcode >= 8 and (length > 125 or not final)):
                raise SmokeFailure("controller inbound frame exceeded limit")
            if len(self.buffer) < offset + 4 + length:
                return
            mask = self.buffer[offset:offset + 4]
            offset += 4
            payload = bytes(value ^ mask[index % 4] for index, value in enumerate(self.buffer[offset:offset + length]))
            del self.buffer[:offset + length]
            if opcode >= 8:
                self.control(opcode, payload)
                continue
            if opcode == 1:
                if self.fragment is not None:
                    raise SmokeFailure("controller received overlapping messages")
                self.fragment = bytearray()
            elif self.fragment is None:
                raise SmokeFailure("controller received orphan continuation")
            self.fragment.extend(payload)
            if len(self.fragment) > MAX_FRAME:
                raise SmokeFailure("controller inbound message exceeded limit")
            if final:
                try:
                    value = json.loads(self.fragment)
                except (UnicodeError, json.JSONDecodeError, RecursionError) as exc:
                    raise SmokeFailure("controller received invalid JSON") from exc
                self.fragment = None
                self.observe(value)


def authenticate_upgrade(raw: bytes, token: str) -> tuple[int, str]:
    """Validate credentials before accepting test telemetry."""
    if len(raw) > MAX_HEADER or not raw.endswith(b"\r\n\r\n"):
        return 400, ""
    try:
        lines = raw.decode("ascii").split("\r\n")
        if lines[0] != "GET /agent/v1/ws HTTP/1.1":
            return 400, ""
        headers = {}
        for line in lines[1:-2]:
            key, value = line.split(":", 1)
            key = key.lower()
            if key in headers:
                return 400, ""
            headers[key] = value.strip()
        if not hmac.compare_digest(headers.get("authorization", ""), "Bearer " + token):
            return 401, ""
        key = headers.get("sec-websocket-key", "")
        if (headers.get("upgrade", "").lower() != "websocket"
                or "upgrade" not in [item.strip() for item in headers.get("connection", "").lower().split(",")]
                or headers.get("sec-websocket-version") != "13"
                or len(base64.b64decode(key, validate=True)) != 16):
            return 400, ""
        return 101, base64.b64encode(hashlib.sha1((key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").encode()).digest()).decode()
    except (ValueError, UnicodeError):
        return 400, ""


class TrustedChild(Child):
    def __init__(self, label, argv, directory, certificate):
        self.label, self.forced_stop = label, False
        self.logged_in = threading.Event()
        self.process = subprocess.Popen(argv, cwd=directory,
            env={**child_environment(), "SSL_CERT_FILE": str(certificate)},
            stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT, start_new_session=True)
        self.reader = threading.Thread(target=self._read_output, daemon=True)
        self.reader.start()


class Capture:
    """TLS peer for address and metrics notifications only."""

    def __init__(self, certificate, key, token):
        self.network, self.facts = None, None
        self.context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        self.context.minimum_version = ssl.TLSVersion.TLSv1_2
        self.context.load_cert_chain(certificate, key)
        self.token = token
        self.lock = threading.Lock()
        self.listener = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        self.listener.bind((LOOPBACK, 0))
        self.listener.listen(4)
        self.listener.settimeout(.2)
        self.port = self.listener.getsockname()[1]
        self.connection, self.session, self.fault = None, None, None
        self.stopped, self.reports, self.sequence = False, 0, 0
        self.thread = threading.Thread(target=self._accept, daemon=True)
        self.thread.start()

    def stop(self):
        self.stopped = True
        self.listener.close()
        self.thread.join(timeout=3)
        if self.thread.is_alive():
            raise SmokeFailure("address test peer did not stop")

    def _observe(self, frame, connection):
        if (not isinstance(frame, dict) or frame.get("jsonrpc") != "2.0"
                or not isinstance(frame.get("params"), dict)):
            raise SmokeFailure("address peer received an invalid RPC envelope")
        if self.token in json.dumps(frame):
            raise SmokeFailure("telemetry leaked its authentication token")
        method, params = frame.get("method"), frame["params"]
        session, sequence = params.get("session_id"), params.get("sequence")
        if (params.get("schema") != 1 or not isinstance(session, str) or not session
                or type(sequence) is not int or not 0 < sequence < 2 ** 64):
            raise SmokeFailure("address peer received invalid observation metadata")
        with self.lock:
            if method == "hello":
                offered = params.get("capabilities", [])
                if self.session is not None or sequence != 1 or not {"metrics.v1", CAPABILITY} <= set(offered):
                    raise SmokeFailure("native address capability was not negotiated")
                self.session, self.sequence = session, 1
                self.facts = copy.deepcopy(params.get("facts"))
                reply = {"jsonrpc": "2.0", "id": frame["id"], "result": {
                    "schema": 1, "session_id": session,
                    "capabilities": [c for c in offered if c in ("metrics.v1", "frp.v1", CAPABILITY)],
                    "report_interval": 1}}
                connection.sendall(ws_frame(json.dumps(reply).encode()))
                return
            if session != self.session or sequence <= self.sequence:
                raise SmokeFailure("address and metrics observations lost session or sequence ownership")
            self.sequence = sequence
            if method == "report":
                if not isinstance(params.get("metrics"), dict) or not isinstance(params.get("facts"), dict):
                    raise SmokeFailure("host observations disappeared during address queries")
                self.reports += 1
                self.facts = copy.deepcopy(params["facts"])
            elif method == "network.addresses":
                value = params.get("snapshot")
                if not isinstance(value, dict) or not all(isinstance(value.get(k), dict) for k in ("ipv4", "ipv6")):
                    raise SmokeFailure("native address snapshot was invalid")
                self.network = copy.deepcopy(value)
            else:
                raise SmokeFailure("address peer received an unnegotiated method")

    def _accept(self):
        while not self.stopped:
            try:
                raw, _ = self.listener.accept()
            except socket.timeout:
                continue
            except OSError:
                return
            connection = None
            try:
                raw.settimeout(2)
                connection = self.context.wrap_socket(raw, server_side=True)
                header = bytearray()
                while b"\r\n\r\n" not in header and len(header) <= 16384:
                    data = connection.recv(4096)
                    if not data:
                        break
                    header.extend(data)
                end = header.find(b"\r\n\r\n")
                status, accept = authenticate_upgrade(bytes(header[:end + 4]) if end >= 0 else bytes(header), self.token)
                if status != 101:
                    raise SmokeFailure("native address peer authentication failed")
                connection.sendall(("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\n"
                    "Connection: Upgrade\r\n" + f"Sec-WebSocket-Accept: {accept}\r\n"
                    + f"X-Frp-Plus-Capabilities: {CAPABILITY}\r\n\r\n").encode())
                with self.lock:
                    self.connection, self.session, self.network = connection, None, None
                connection.settimeout(.25)

                def control(opcode, payload):
                    if opcode == 9:
                        connection.sendall(ws_frame(payload, 10))
                    elif opcode == 8:
                        raise ConnectionAbortedError()

                parser = ControlFrames(lambda frame: self._observe(frame, connection), control)
                parser.feed(bytes(header[end + 4:]))
                while not self.stopped:
                    try:
                        data = connection.recv(65536)
                    except socket.timeout:
                        continue
                    if not data:
                        break
                    parser.feed(data)
            except SmokeFailure as error:
                with self.lock:
                    self.fault = str(error)
            except (OSError, ValueError):
                pass
            finally:
                with self.lock:
                    if self.connection is connection:
                        self.connection, self.session = None, None
                if connection is not None:
                    connection.close()
                raw.close()

    def observation(self):
        with self.lock:
            if self.fault:
                raise SmokeFailure(self.fault)
            return copy.deepcopy(self.network), copy.deepcopy(self.facts), self.reports


class IPFixture:
    def __init__(self, certificate, key):
        self.lock, self.mode, self.requests = threading.Lock(), "good", {4: 0, 6: 0}
        owner = self

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                family = 6 if self.server.address_family == socket.AF_INET6 else 4
                with owner.lock:
                    owner.requests[family] += 1
                    mode = owner.mode
                if self.path != "/ip":
                    self.send_error(404)
                    return
                body = ((ANSWERS[family] if mode == "good" else {4: "10.0.0.1", 6: "fd00::1"}[family]) + "\n").encode()
                self.send_response(503 if mode == "error" else 200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *_args):
                pass

        class IPv6HTTP(ThreadingHTTPServer):
            address_family = socket.AF_INET6

            def server_bind(self):
                self.socket.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)
                super().server_bind()

        self.servers, self.threads = [], []
        try:
            first = ThreadingHTTPServer((LOOPBACK, 0), Handler)
            self.servers.append(first)
            self.port = first.server_address[1]
            self.servers.append(IPv6HTTP(("::1", self.port), Handler))
            context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
            context.minimum_version = ssl.TLSVersion.TLSv1_2
            context.load_cert_chain(certificate, key)
            for server in self.servers:
                server.daemon_threads = True
                server.socket = context.wrap_socket(server.socket, server_side=True)
                thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": .05}, daemon=True)
                thread.start()
                self.threads.append(thread)
        except Exception:
            self.close()
            raise

    def set_mode(self, mode):
        with self.lock:
            self.mode = mode

    def counts(self):
        with self.lock:
            return dict(self.requests)

    def close(self):
        for server in self.servers[:len(self.threads)]:
            server.shutdown()
        for server in self.servers:
            server.server_close()
        for thread in self.threads:
            thread.join(timeout=2)
            if thread.is_alive():
                raise SmokeFailure("address fixture did not stop")


def tls_material(root):
    certificate, key = root / "fixture.crt", root / "fixture.key"
    for path in (certificate, key):
        write_private(path, "")
    result = subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
        "-subj", "/CN=localhost", "-addext", "subjectAltName=DNS:localhost,IP:127.0.0.1",
        "-addext", "basicConstraints=critical,CA:TRUE", "-keyout", str(key), "-out", str(certificate)],
        env=child_environment(), stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL, timeout=30)
    if result.returncode:
        raise SmokeFailure("disposable address certificate generation failed")
    for path in (certificate, key):
        path.chmod(0o600)
    return certificate, key


def run(agent, server, timeout):
    if not sys.platform.startswith("linux"):
        raise SmokeFailure("native system-root address acceptance requires Linux")
    with tempfile.TemporaryDirectory(prefix="frp-plus-public-ip-") as temporary, ExitStack() as stack:
        root = Path(temporary).resolve()
        certificate, key = tls_material(root)
        token = secrets.token_urlsafe(48)
        token_file = root / "agent.token"
        write_private(token_file, token + "\n")
        fixture = IPFixture(certificate, key)
        stack.callback(fixture.close)
        peer = Capture(certificate, key, token)
        stack.callback(peer.stop)
        ports = [stack.enter_context(reserve_port()) for _ in range(2)]
        control_port, remote_port = [p.getsockname()[1] for p in ports]
        echo_port = stack.enter_context(echo_server())
        frp_token = secrets.token_urlsafe(32)
        server_config = root / "server.toml"
        write_private(server_config, f'bindAddr = "{LOOPBACK}"\nproxyBindAddr = "{LOOPBACK}"\nbindPort = {control_port}\n'
            f'auth.token = {json.dumps(frp_token)}\nallowPorts = [{{single={remote_port}}}]\nlog.level = "error"\n')
        store_dir = root / "native"
        store_dir.mkdir(mode=0o700)
        store = store_dir / "store.json"
        original_store = (json.dumps({"proxies": [{"name": "address-smoke", "type": "tcp", "localIP": LOOPBACK,
            "localPort": echo_port, "remotePort": remote_port}], "visitors": []}, separators=(",", ":")) + "\n").encode()
        write_private(store, original_store.decode())
        config = root / "agent.toml"
        base = (f'serverAddr = "{LOOPBACK}"\nserverPort = {control_port}\nloginFailExit = false\n'
            f'auth.token = {json.dumps(frp_token)}\nlog.level = "error"\nstore.path = {json.dumps(str(store))}\n'
            f'[telemetry]\nenabled = true\nendpoint = "wss://127.0.0.1:{peer.port}/agent/v1/ws"\n'
            f'tokenFile = {json.dumps(str(token_file))}\ncaFile = {json.dumps(str(certificate))}\nintervalSeconds = 1\n')

        def launch(mode="enabled"):
            public = (f'\n[telemetry.publicIP]\nenabled = {str(mode == "enabled").lower()}\nintervalSeconds = 30\n'
                f'timeoutSeconds = 2\nroundTimeoutSeconds = 4\nendpoints = ["https://localhost:{fixture.port}/ip"]\n') if mode != "nil" else ""
            staging = config.with_suffix(".next")
            write_private(staging, base + public)
            staging.replace(config)
            child = TrustedChild("address Agent", [str(agent), "-c", str(config)], root, certificate)
            stack.callback(child.stop)
            reports = peer.observation()[2]
            wait_for("address telemetry and native forwarding", lambda: peer.observation()[2] >= reports + 2
                and echo_matches(remote_port), (child, frps), timeout)
            require_payload(remote_port)
            return child

        for p in ports:
            p.close()
        frps = TrustedChild("address frps", [str(server), "-c", str(server_config)], root, certificate)
        stack.callback(frps.stop)
        active = launch()

        def dual_stack_ready():
            snapshot, _, _ = peer.observation()
            return snapshot and all(
                snapshot[f"ipv{family}"]["state"] == "fresh"
                and snapshot[f"ipv{family}"]["address"] == ANSWERS[family] for family in (4, 6)
            )

        try:
            wait_for("separate IPv4 and IPv6 exit observations", dual_stack_ready, (active, frps), timeout)
        except SmokeFailure as exc:
            if not all(fixture.counts().values()):
                raise SmokeFailure(
                    "both HTTPS listeners must receive traffic. Check the test guest's localhost "
                    "aliases for 127.0.0.1 and ::1 in /etc/hosts and its temporary TLS trust"
                ) from exc
            raise
        first, facts, reports = peer.observation()
        if any(facts.get(f"ipv{family}", {}).get("value") == ANSWERS[family] for family in (4, 6)):
            raise SmokeFailure("exit discovery silently replaced local interface facts")
        if any(fixture.counts()[family] < 1 for family in (4, 6)):
            raise SmokeFailure("address families did not perform independent HTTPS queries")
        fixture.set_mode("error")
        wait_for("failed refresh with last-known address", lambda: all(
            peer.observation()[0][f"ipv{family}"]["state"] == "stale"
            and peer.observation()[0][f"ipv{family}"]["error"] == "http_status" for family in (4, 6)),
            (active, frps), timeout)
        stale, _, current_reports = peer.observation()
        if current_reports <= reports or any(stale[f"ipv{family}"]["address"] != first[f"ipv{family}"]["address"]
                or stale[f"ipv{family}"]["last_success_at"] != first[f"ipv{family}"]["last_success_at"] for family in (4, 6)):
            raise SmokeFailure("failed query lost prior evidence or stopped host metrics")
        require_payload(remote_port)
        active.stop()
        fixture.set_mode("invalid")
        active = launch()
        wait_for("private response rejected without an exit value", lambda: all(
            peer.observation()[0] and peer.observation()[0][f"ipv{family}"]["state"] == "unavailable"
            and peer.observation()[0][f"ipv{family}"]["error"] == "invalid_address"
            and peer.observation()[0][f"ipv{family}"]["address"] is None for family in (4, 6)), (active, frps), timeout)
        active.stop()
        for mode in ("disabled", "nil"):
            before = fixture.counts()
            active = launch(mode)
            value = peer.observation()[0]
            if not value or any(value[f"ipv{family}"]["state"] != "disabled" for family in (4, 6)):
                raise SmokeFailure("legacy or disabled discovery was not explicitly disabled")
            if fixture.counts() != before:
                raise SmokeFailure("disabled discovery made an outbound query")
            active.stop()
        if store.read_bytes() != original_store:
            raise SmokeFailure("address configuration restart changed native Store")
        print("PASS verified TLS, separate address families, stale evidence, invalid/private rejection, disabled/nil no-query, live metrics and TCP payload, preserved native Store", flush=True)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--agent", type=Path, required=True)
    parser.add_argument("--server", type=Path, required=True)
    parser.add_argument("--timeout", type=positive_timeout, default=45)
    args = parser.parse_args(argv)
    for path in (args.agent, args.server):
        if not path.is_file():
            parser.error("native binary is unavailable")
    signal.signal(signal.SIGINT, interrupted)
    signal.signal(signal.SIGTERM, interrupted)
    try:
        run(args.agent.resolve(), args.server.resolve(), args.timeout)
    except (SmokeFailure, OSError, ValueError, subprocess.TimeoutExpired) as error:
        print("FAIL " + str(error) if isinstance(error, SmokeFailure) else "FAIL isolated address fixture failed", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
