#!/usr/bin/env python3
"""Initialize a loopback demonstration with private history and administration."""
from __future__ import annotations

import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import subprocess
import sys
import tempfile
import time
import sqlite3
import stat
from contextlib import closing
from urllib.parse import urlsplit

ROOT = Path(__file__).resolve().parents[1]
KEYS = {"FRP_MONITOR_PORT", "FRP_SERVER_PORT", "FRP_MONITOR_INTERVAL_SECONDS", "FRP_MONITOR_RETENTION_DAYS", "FRP_AGENT_NAME", "FRP_AGENT_IFACE", "FRP_MONITOR_HISTORY_DATA_PATH", "FRP_GITHUB_CLIENT_ID", "FRP_GITHUB_CLIENT_SECRET_FILE", "FRP_GITHUB_CALLBACK_URL", "FRP_GITHUB_ADMIN_IDS"}


# The installation directory of frp-plus-overview holds its configuration. The
# control database, certificates and history are in its data/ directory, which
# only the service can open.
CONFIG = "frp-plus-overview.toml"
REGION_KEYS = {"id": str, "number": int, "name": str, "serverAddr": str, "serverPort": int, "token": str}
DATA_FILES = ("control.sqlite", "local.crt", "local.key", "tls.crt", "tls.key")


def github_admin_ids(raw):
    if not raw.strip():
        return []
    ids = [part.strip() for part in raw.split(",")]
    if len(ids) > 32 or len(ids) != len(set(ids)) or any(
            not re.fullmatch(r"[1-9][0-9]{0,18}", value) or int(value) > 2**63 - 1 for value in ids):
        raise ValueError("expected up to 32 distinct positive numeric GitHub account IDs")
    return [int(value) for value in ids]


def settings(root=ROOT, environment=None):
    env = os.environ if environment is None else environment
    values = {"FRP_MONITOR_PORT": "7402", "FRP_SERVER_PORT": "9737", "FRP_MONITOR_INTERVAL_SECONDS": "5",
              "FRP_MONITOR_RETENTION_DAYS": "7", "FRP_AGENT_NAME": "本地演示节点", "FRP_AGENT_IFACE": "", "FRP_MONITOR_HISTORY_DATA_PATH": "",
              "FRP_GITHUB_CLIENT_ID": "", "FRP_GITHUB_CLIENT_SECRET_FILE": "", "FRP_GITHUB_CALLBACK_URL": "", "FRP_GITHUB_ADMIN_IDS": ""}
    path = root / ".env"
    if path.exists():
        data = path.read_bytes()
        if len(data) > 1024 * 1024:
            raise ValueError(".env exceeds the size limit")
        for line in data.decode("utf-8").splitlines():
            line = line.strip()
            if line.startswith("export "):
                line = line[7:].strip()
            if not line or line.startswith("#") or "=" not in line:
                continue
            key, value = line.split("=", 1)
            key, value = key.strip(), value.strip()
            if key not in KEYS or key in env:
                continue
            if value.startswith(("'", '"')):
                if len(value) < 2 or value[-1] != value[0]:
                    raise ValueError("unclosed quoted configuration value")
                value = value[1:-1]
            else:
                value = value.split(" #", 1)[0].rstrip()
            values[key] = value
    values.update({key: env[key] for key in KEYS if key in env})
    if any("$" in v or "`" in v or any(ord(c) < 32 for c in v) for v in values.values()):
        raise ValueError("configuration must use literal values without control characters")
    for key in ("FRP_MONITOR_PORT", "FRP_SERVER_PORT", "FRP_MONITOR_INTERVAL_SECONDS", "FRP_MONITOR_RETENTION_DAYS"):
        values[key] = int(values[key])
        maximum = 365 if key.endswith("DAYS") else 60 if key.endswith("SECONDS") else 65535
        if not 1 <= values[key] <= maximum:
            raise ValueError("port or reporting interval out of range")
    if values["FRP_MONITOR_PORT"] == values["FRP_SERVER_PORT"]:
        raise ValueError("frps and the overview require different ports")
    if not values["FRP_AGENT_NAME"].strip() or len(values["FRP_AGENT_NAME"].encode()) > 128:
        raise ValueError("node label must contain 1..128 UTF-8 bytes")
    if len(values["FRP_AGENT_IFACE"].encode()) > 1024:
        raise ValueError("interface filter too long")
    history_path = values["FRP_MONITOR_HISTORY_DATA_PATH"].strip()
    if history_path and (".." in Path(history_path).parts or history_path == "."):
        raise ValueError("history directory must not contain parent traversal")
    values["FRP_MONITOR_HISTORY_DATA_PATH"] = history_path
    values["FRP_GITHUB_ADMIN_IDS"] = github_admin_ids(values["FRP_GITHUB_ADMIN_IDS"])
    oauth = [values[key] for key in ("FRP_GITHUB_CLIENT_ID", "FRP_GITHUB_CLIENT_SECRET_FILE", "FRP_GITHUB_CALLBACK_URL", "FRP_GITHUB_ADMIN_IDS")]
    if any(oauth) and not all(oauth):
        raise ValueError("GitHub login requires client ID, secret file, callback URL and administrator IDs together")
    if values["FRP_GITHUB_CALLBACK_URL"]:
        callback = urlsplit(values["FRP_GITHUB_CALLBACK_URL"])
        if callback.scheme != "https" or not callback.hostname or callback.username or callback.password or callback.query or callback.fragment or callback.path != "/api/admin/v1/auth/github/callback":
            raise ValueError("GitHub callback must be an HTTPS URL ending in /api/admin/v1/auth/github/callback")
    return values


def directory(name: str) -> Path:
    path = Path(name)
    if not path.is_absolute():
        path = ROOT / path
    allowed = ROOT / "data"
    if ".." in path.parts or allowed not in path.parents or path == allowed:
        raise ValueError("demo directory must be a child of frp-plus/data")
    return path


def private(path: Path, text: str):
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8", newline="\n") as stream:
        stream.write(text)


def read_private(path, limit=1024 * 1024, modes=(0o600,)):
    """Read one bounded private file. The mode check catches a secret left readable by others."""
    with open(path, "rb") as stream:
        if stat.S_IMODE(os.fstat(stream.fileno()).st_mode) not in modes:
            raise ValueError("private files must have mode " + " or ".join(f"{mode:04o}" for mode in modes))
        value = stream.read(limit + 1)
    if len(value) > limit:
        raise ValueError("input exceeds size limit")
    return value


def _history_directory(value, destination, *, check_files=True):
    """Resolve optional history inside the private data directory, without creating it."""
    if not value:
        return ""
    requested = Path(value)
    if ".." in requested.parts:
        raise ValueError("history directory must not contain parent traversal")
    path = requested if requested.is_absolute() else destination / requested
    if path == destination or destination not in path.parents:
        raise ValueError("history directory must be inside the private data directory")
    relative = path.relative_to(destination)
    if relative.parts[0] in {"control.sqlite-wal", "control.sqlite-shm", *DATA_FILES}:
        raise ValueError("history directory conflicts with a runtime file")
    current = path
    while check_files and current != destination:
        if current.exists() and not current.is_dir():
            raise ValueError("history directory must not pass through a regular file")
        if current.exists() and stat.S_IMODE(current.stat().st_mode) != 0o700:
            raise ValueError("history directory must be private (0700)")
        current = current.parent
    return str(path)


def control_database(path: Path, *, region=None, node_name=None, token=None):
    """Create the current schema, with an optional first node."""
    private(path, "")
    with closing(sqlite3.connect(path)) as database:
        database.executescript((ROOT / "monitor/control/schema.sql").read_text(encoding="utf-8"))
        with database:
            if node_name is not None:
                if not token or not region:
                    raise ValueError("node region and token are required")
                now = time.time_ns() // 1_000_000
                database.execute("INSERT INTO nodes(region,name,token_sha256,created_at_ms,updated_at_ms) VALUES(?,?,?,?,?)", (region, node_name, hashlib.sha256(token.encode()).hexdigest(), now, now))
        if database.execute("PRAGMA integrity_check").fetchone() != ("ok",):
            raise ValueError("control database initialization failed")


def toml_value(value):
    """Encode TOML strings and arrays without JSON-only surrogate escapes."""
    return json.dumps(value, ensure_ascii=False)


def github_config(config):
    """Render the OAuth settings with the content of the configured secret file."""
    secret_path = config["FRP_GITHUB_CLIENT_SECRET_FILE"]
    secret = ""
    if secret_path:
        source = Path(secret_path).expanduser()
        if not source.is_absolute():
            source = ROOT / source
        secret = read_private(source, 4096).decode("utf-8").strip()
        if not 8 <= len(secret.encode("utf-8")) <= 256 or any(char in secret for char in "\0\r\n\t "):
            raise ValueError("GitHub secret file contains an invalid value")
    return (f'githubClientID = {toml_value(config["FRP_GITHUB_CLIENT_ID"])}\n'
            f'githubClientSecret = {toml_value(secret)}\n'
            f'githubCallbackURL = {toml_value(config["FRP_GITHUB_CALLBACK_URL"])}\n'
            f'githubAdminIDs = {toml_value(config["FRP_GITHUB_ADMIN_IDS"])}\n')


def render_auth(token):
    """The login token, in the native syntax both frps.toml and frpc.toml use."""
    return f'auth.method = "token"\nauth.token = {toml_value(token)}\n'


def render_region(region):
    """One [[regions]] entry. The program checks the values; here only the shape counts."""
    if not isinstance(region, dict) or set(region) != set(REGION_KEYS) or any(type(region[key]) is not kind for key, kind in REGION_KEYS.items()):
        raise ValueError("a region needs exactly " + ", ".join(REGION_KEYS))
    return "\n[[regions]]\n" + "".join(f"{key} = {toml_value(region[key])}\n" for key in REGION_KEYS)


def render_monitor(config, data, *, bind, regions, cert_file="", key_file=""):
    """The content of frp-plus-overview.toml."""
    q = lambda name: toml_value(str(data / name))
    return (f'bindAddr = {toml_value(bind)}\nbindPort = {config["FRP_MONITOR_PORT"]}\n'
            + (f'certFile = {q(cert_file)}\nkeyFile = {q(key_file)}\n' if cert_file else '')
            + f'databaseFile = {q("control.sqlite")}\n'
            f'reportIntervalSeconds = {config["FRP_MONITOR_INTERVAL_SECONDS"]}\n'
            f'historyDataPath = {toml_value(_history_directory(config["FRP_MONITOR_HISTORY_DATA_PATH"], data))}\n'
            f'retentionDays = {config["FRP_MONITOR_RETENTION_DAYS"]}\n' + github_config(config)
            + "".join(render_region(region) for region in regions))


def render_agent(config, data, *, endpoint, token, ca_file="", allow_insecure_loopback=False):
    """The content of frp-plus-agent.toml."""
    return (f'endpoint = {toml_value(endpoint)}\ntoken = {toml_value(token)}\n'
            f'iface = {toml_value(config["FRP_AGENT_IFACE"])}\n'
            f'allowInsecureLoopback = {str(allow_insecure_loopback).lower()}\n'
            + (f'caFile = {toml_value(str(data / ca_file))}\n' if ca_file else ''))


def new_directory(destination: Path, write):
    """Write a new directory beside its final place, then move it there in one step.

    A failed write leaves nothing behind and never touches an existing directory."""
    if destination.exists() or not destination.parent.is_dir():
        raise ValueError("destination must be new, with an existing parent directory")
    stage = Path(tempfile.mkdtemp(prefix=".frp-init-", dir=destination.parent))
    try:
        write(stage, destination)
        if destination.exists():
            raise ValueError("destination already exists")
        os.rename(stage, destination)
    finally:
        if stage.exists():
            shutil.rmtree(stage)
    return destination


def initialize(destination: Path, *, plain_http=False, config=None):
    c = settings() if config is None else config
    if destination.exists():
        raise ValueError("demo directory exists; use it or select another --directory")
    # Unlike a deployment, the demo may create the folders above its directory.
    destination.parent.mkdir(parents=True, exist_ok=True)

    def write(staging, _):
        token = base64.urlsafe_b64encode(secrets.token_bytes(32)).decode().rstrip("=")
        files, data = staging / "data", destination / "data"
        files.mkdir(mode=0o700)
        control_database(files / "control.sqlite", region="local", node_name=c["FRP_AGENT_NAME"], token=token)
        if not plain_http:
            try:
                result = subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "30",
                    "-subj", "/CN=frp-plus-local", "-addext", "subjectAltName=IP:127.0.0.1",
                    "-keyout", str(files / "local.key"), "-out", str(files / "local.crt")], capture_output=True, timeout=30)
            except subprocess.TimeoutExpired as exc:
                raise ValueError("local TLS certificate generation timed out") from exc
            if result.returncode:
                raise ValueError("local TLS certificate generation failed (OpenSSL with -addext required)")
            (files / "local.key").chmod(0o600)
            (files / "local.crt").chmod(0o600)
        frp_token = secrets.token_hex(32)
        auth = render_auth(frp_token)
        private(staging / "frps.toml", f'bindAddr = "127.0.0.1"\nbindPort = {c["FRP_SERVER_PORT"]}\nproxyBindAddr = "127.0.0.1"\n' + auth)
        private(staging / CONFIG, render_monitor(c, data, bind="127.0.0.1",
            regions=[{"id": "local", "number": 1, "name": "本机", "serverAddr": "127.0.0.1", "serverPort": c["FRP_SERVER_PORT"], "token": frp_token}],
            cert_file="" if plain_http else "local.crt", key_file="" if plain_http else "local.key"))
        scheme = "ws" if plain_http else "wss"
        private(staging / "frpc.toml", f'serverAddr = "127.0.0.1"\nserverPort = {c["FRP_SERVER_PORT"]}\nclientID = "local-demo"\nloginFailExit = false\n' + auth)
        private(staging / "frp-plus-agent.toml", render_agent(c, data, token=token,
            endpoint=f'{scheme}://127.0.0.1:{c["FRP_MONITOR_PORT"]}/agent/v1/ws',
            ca_file="" if plain_http else "local.crt", allow_insecure_loopback=plain_http))
    return new_directory(destination, write)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("init",))
    parser.add_argument("--directory", default="data/local")
    parser.add_argument("--http", action="store_true", help="explicit plaintext loopback demonstration")
    args = parser.parse_args()
    path = initialize(directory(args.directory), plain_http=args.http)
    print(f"Initialized private local configuration: {path}")


if __name__ == "__main__":
    try:
        main()
    except KeyboardInterrupt:
        pass
    except (OSError, ValueError, sqlite3.Error) as exc:
        # Print the reason: the messages hold fixed text, paths or a port value, never a credential.
        print(f"frp-plus local initialization failed: {type(exc).__name__}: {exc}", file=sys.stderr)
        raise SystemExit(1)
