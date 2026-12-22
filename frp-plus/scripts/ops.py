#!/usr/bin/env python3
"""Private configuration, consistent SQLite backups, restore and systemd unit rendering."""
from __future__ import annotations

import argparse
from contextlib import closing
import hashlib
import io
import ipaddress
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import sqlite3
import stat
import sys
import tarfile
import tempfile
import time
import tomllib

# The tools sit in the installation directory: leave no __pycache__ there.
sys.dont_write_bytecode = True

from local import (SERVER_CONFIGS, AGENT_CONFIGS, DATA_FILES, private, read_private, settings, control_database,
                   _history_directory, toml_value, render_auth, render_monitor, new_directory)

DATABASE = 'data/control.sqlite'
FILES = frozenset((*SERVER_CONFIGS, *AGENT_CONFIGS, *('data/' + name for name in DATA_FILES)))
MAX_FILE = 1024 * 1024 * 1024
# application_id and user_version of a control database this release wrote. They
# equal the PRAGMA lines in monitor/control/schema.sql; no other version restores.
DATABASE_IDENTITY = ((1179798836,), (15,))
PATH_KEYS = frozenset(('caFile', 'certFile', 'keyFile', 'databaseFile', 'historyDataPath'))


def absolute_path(value):
    return Path(os.path.abspath(value))


def private_directory(value):
    path = absolute_path(value)
    if not path.is_dir() or stat.S_IMODE(path.stat().st_mode) != 0o700:
        raise ValueError(f'{path} must be a directory with mode 0700')
    return path


def literal(value, name):
    # Reject all whitespace (including spaces and tabs), not just control characters.
    if not value.strip() or len(value.encode()) > 128 or any(c.isspace() or ord(c) < 32 for c in value):
        raise ValueError('invalid ' + name)
    return toml_value(value)


def server_init(args):
    config = settings()
    literal(args.server_id, 'server ID')
    address = str(ipaddress.ip_address(args.bind))
    cert = read_private(args.tls_cert)
    key = read_private(args.tls_key)
    def write(stage, final):
        data = stage / 'data'
        data.mkdir(mode=0o700)
        control_database(data / 'control.sqlite')
        private(data / 'tls.crt', cert.decode('utf-8'))
        private(data / 'tls.key', key.decode('utf-8'))
        # Verify the exact bytes being installed, even if a certificate renewal
        # replaced the original paths after read_private returned.
        import ssl
        ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER).load_cert_chain(data / 'tls.crt', data / 'tls.key')
        private(stage / 'frps.toml', f'bindAddr = {toml_value(address)}\nbindPort = {config["FRP_SERVER_PORT"]}\n'
                + render_auth(secrets.token_hex(32)))
        private(stage / 'frp-plus.toml', render_monitor(config, final / 'data', bind=address, server_id=args.server_id,
                    cert_file="tls.crt", key_file="tls.key"))
    return add_to_directory(absolute_path(args.directory), write)


def add_to_directory(directory, write):
    """Write an installation into a directory that may already hold the programs.

    Everything is written aside first. A name that is taken stops the run before
    anything is moved, so an existing installation is never touched."""
    if not directory.exists():
        return new_directory(directory, write)
    stage = Path(tempfile.mkdtemp(prefix='.frp-init-', dir=directory))
    moved = []
    try:
        write(stage, directory)
        names = sorted(path.name for path in stage.iterdir())
        for name in names:
            if os.path.lexists(directory / name):
                raise ValueError(f'{directory / name} exists already')
        for name in names:
            os.rename(stage / name, directory / name)
            moved.append(name)
    except BaseException:
        for name in moved:
            os.rename(directory / name, stage / name)
        raise
    finally:
        shutil.rmtree(stage)
    return directory


def installation_files(folder, reference_directory=None):
    """Read the files of an installation, except its database, by their relative names."""
    data = folder / 'data'
    reference_data = (folder if reference_directory is None else reference_directory) / 'data'
    files = {}
    for name in sorted(FILES - {DATABASE}):
        path = folder / name
        if path.exists():
            # Root may own a configuration file that the service only reads through its group.
            files[name] = read_private(path, modes=(0o600,) if name.startswith('data/') else (0o600, 0o640))
    configs = [name for name in (*SERVER_CONFIGS, *AGENT_CONFIGS) if name in files]
    if not configs or any(len(set(pair) & set(configs)) == 1 for pair in (SERVER_CONFIGS, AGENT_CONFIGS)):
        raise ValueError('requires frps.toml with frp-plus.toml, or frpc.toml with frp-plus-agent.toml')
    # Reject references to files outside: a restore must not silently depend on files absent from its backup.
    def check(value):
        if isinstance(value, dict):
            for key, item in value.items():
                if item and key in ('includes', 'tokenSource') or key == 'store' and isinstance(item, dict) and item.get('path'):
                    raise ValueError(f'backup does not cover the files that {key} refers to')
                if key in PATH_KEYS and isinstance(item, str) and item:
                    path = Path(item)
                    if key == 'historyDataPath':
                        history = Path(_history_directory(item, reference_data, check_files=False))
                        _history_directory(str(data / history.relative_to(reference_data)), data)
                        continue
                    if path.parent != reference_data or path.name not in DATA_FILES:
                        raise ValueError('backup requires all file references inside the data directory')
                    if 'data/' + path.name not in files and 'data/' + path.name != DATABASE:
                        raise ValueError('referenced private file is missing')
                check(item)
        elif isinstance(value, list):
            for item in value:
                check(item)
    for name in configs:
        check(tomllib.loads(files[name].decode('utf-8')))
    if 'frp-plus.toml' in files:
        private_directory(data)
        if not (folder / DATABASE).is_file():
            raise ValueError('control database is required for server installations')
    return files


def database_snapshot(source, target):
    # WAL-aware online backup; never copy the live database/WAL files separately.
    if stat.S_IMODE(source.stat().st_mode) != 0o600:
        raise ValueError('database must be a 0600 file')
    private(target, '')
    deadline = time.monotonic() + 30
    with closing(sqlite3.connect(source.as_uri() + '?mode=ro', uri=True, timeout=2)) as reader:
        page_size = reader.execute('PRAGMA page_size').fetchone()[0]
        if reader.execute('PRAGMA page_count').fetchone()[0] * page_size > MAX_FILE:
            raise ValueError('database backup exceeds size budget')
        def progress(status, remaining, total):
            if time.monotonic() > deadline or total * page_size > MAX_FILE:
                raise ValueError('database backup exceeds time/size budget')
        with closing(sqlite3.connect(target, timeout=2)) as writer:
            reader.backup(writer, pages=128, progress=progress, sleep=0.05)
            integrity_check(writer, deadline)
            writer.execute('PRAGMA journal_mode=DELETE')
    if target.stat().st_size > MAX_FILE:
        raise ValueError('database backup exceeds size budget')


def integrity_check(connection, deadline):
    connection.set_progress_handler(lambda: int(time.monotonic() > deadline), 10000)
    try:
        if time.monotonic() > deadline or connection.execute('PRAGMA integrity_check').fetchone() != ('ok',):
            raise ValueError('database integrity check failed or exceeded its time budget')
    finally:
        connection.set_progress_handler(None, 0)


def remap_paths(text, old, final):
    """Rewrite only generated path assignments, never equal non-path strings.

    Generated files use one-line JSON-compatible quoted TOML strings. Parse each
    proposed replacement to preserve this constraint; reject unsupported manual
    path edits when installation_files subsequently validates the restored result.
    """
    names = '|'.join(sorted(PATH_KEYS))
    assignment = re.compile(r'^(\s*(?:[A-Za-z0-9_-]+\.)*(?:' + names + r')\s*=\s*)("(?:[^"\\]|\\.)*")(\s*(?:#.*)?)$')
    replacements = {str(Path(old) / 'data' / name): str(final / 'data' / name) for name in DATA_FILES}
    history = tomllib.loads(text).get('historyDataPath', '')
    if history:
        history = Path(_history_directory(history, Path(old) / 'data', check_files=False))
        replacements[str(history)] = str(final / history.relative_to(old))
    lines = []
    for line in text.splitlines(keepends=True):
        ending = '\n' if line.endswith('\n') else ''
        match = assignment.fullmatch(line.removesuffix('\n'))
        if match:
            value = tomllib.loads('value = ' + match[2])['value']
            if value in replacements:
                line = match[1] + toml_value(replacements[value]) + match[3] + ending
        lines.append(line)
    result = ''.join(lines)
    def remap(value):
        if isinstance(value, dict):
            return {key: replacements.get(item, item) if key in PATH_KEYS and isinstance(item, str)
                    else remap(item) for key, item in value.items()}
        if isinstance(value, list):
            return [remap(item) for item in value]
        return value
    # A manual multiline string can contain text resembling an assignment.
    # Never let a lexical replacement silently alter that non-path content.
    if tomllib.loads(result) != remap(tomllib.loads(text)):
        raise ValueError('unsupported manual TOML path formatting')
    return result


def backup(directory, output):
    folder = absolute_path(directory)
    output = absolute_path(output)
    private_directory(output.parent)
    if output.exists() or output == folder or folder in output.parents:
        raise ValueError('backup output must be new and outside the installation directory')
    files = installation_files(folder)
    with tempfile.TemporaryDirectory(prefix='.frp-backup-', dir=output.parent) as temporary:
        temporary = Path(temporary)
        if (folder / DATABASE).exists():
            database_snapshot(folder / DATABASE, temporary / 'control.sqlite')
        manifest = {'format': 3, 'original_directory': str(folder), 'created_at': int(time.time()), 'sha256': {}}
        payload = {**files}
        if (temporary / 'control.sqlite').exists():
            payload[DATABASE] = temporary / 'control.sqlite'
        staged = temporary / 'backup.tar.gz'
        private(staged, '')
        with tarfile.open(staged, 'w:gz', format=tarfile.USTAR_FORMAT) as archive:
            for name, value in sorted(payload.items()):
                size = value.stat().st_size if isinstance(value, Path) else len(value)
                digest = hashlib.sha256()
                source = value.open('rb') if isinstance(value, Path) else io.BytesIO(value)
                with source:
                    while chunk := source.read(1024 * 1024):
                        digest.update(chunk)
                    source.seek(0)
                    info = tarfile.TarInfo(name)
                    info.size, info.mode = size, 0o600
                    archive.addfile(info, source)
                manifest['sha256'][name] = digest.hexdigest()
            data = json.dumps(manifest, sort_keys=True).encode()
            info = tarfile.TarInfo('BACKUP.json')
            info.size, info.mode = len(data), 0o600
            archive.addfile(info, io.BytesIO(data))
        # Link only a completely written archive, never overwrite an existing backup.
        os.link(staged, output)
    return output


def restore(archive_path, directory):
    if stat.S_IMODE(os.stat(archive_path).st_mode) != 0o600:
        raise ValueError('backup must be a 0600 file')
    def write(stage, final):
        # Members are written under their own names, so only the fixed file
        # names of an installation are accepted, each once.
        (stage / 'data').mkdir(mode=0o700)
        with tarfile.open(archive_path, 'r:gz') as archive:
            names = set()
            for member in archive:
                if not member.isfile() or member.name not in FILES | {'BACKUP.json'} or member.name in names:
                    raise ValueError('invalid backup inventory')
                names.add(member.name)
                with archive.extractfile(member) as source:
                    dest = os.open(stage / member.name, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
                    with os.fdopen(dest, 'wb') as target:
                        shutil.copyfileobj(source, target, 1024 * 1024)
            # Read to the end, where gzip compares its checksum of the whole archive.
            while archive.fileobj.read(1024 * 1024):
                pass
        # tarfile ends quietly at a damaged header, so a cut-off archive shows up here.
        if 'BACKUP.json' not in names:
            raise ValueError('backup manifest is missing')
        manifest = json.loads(read_private(stage / 'BACKUP.json'))
        if not isinstance(manifest, dict):
            raise ValueError('invalid backup manifest')
        hashes = manifest.get('sha256')
        old = manifest.get('original_directory')
        if (manifest.get('format') != 3 or not isinstance(old, str) or not Path(old).is_absolute()
                or not isinstance(hashes, dict) or set(hashes) != names - {'BACKUP.json'}):
            raise ValueError('invalid backup manifest')
        for name, expected in hashes.items():
            with (stage / name).open('rb') as source:
                if hashlib.file_digest(source, 'sha256').hexdigest() != expected:
                    raise ValueError('backup checksum mismatch')
        db = stage / DATABASE
        if db.exists():
            with closing(sqlite3.connect(db.as_uri() + '?mode=ro', uri=True)) as connection:
                integrity_check(connection, time.monotonic() + 30)
                if (connection.execute('PRAGMA application_id').fetchone(), connection.execute('PRAGMA user_version').fetchone()) != DATABASE_IDENTITY:
                    raise ValueError('unsupported control database schema')
        # Generated TOML uses JSON-compatible quoted strings for file paths.
        for name in (*SERVER_CONFIGS, *AGENT_CONFIGS):
            path = stage / name
            if path.exists():
                text = path.read_text(encoding='utf-8')
                text = remap_paths(text, old, final)
                tomllib.loads(text)
                path.write_text(text, encoding='utf-8')
        (stage / 'BACKUP.json').unlink()
        installation_files(stage, final)
    return add_to_directory(absolute_path(directory), write)


def systemd_unit(directory, binary_directory, user='frp-plus'):
    """The unit of the server. A node's unit is written by packaging/install-agent.sh."""
    # Restrict characters to avoid systemd specifier/environment/line injection.
    for value in (directory, binary_directory):
        if not re.fullmatch(r'/[A-Za-z0-9_./-]+', value) or '..' in Path(value).parts:
            raise ValueError('systemd paths require absolute paths without whitespace or specifiers')
    if not re.fullmatch(r'[a-z_][a-z0-9_-]{0,30}', user):
        raise ValueError('invalid systemd user')
    # TimeoutStopSec stays above the 9 seconds frps gives the monitor to write
    # what it already accepted (ShutdownTimeout in monitor/service.go plus one).
    return f'''[Unit]
Description=FRP Plus server
Wants=network-online.target
After=network-online.target
StartLimitIntervalSec=60
StartLimitBurst=5

[Service]
Type=simple
User={user}
Group={user}
UMask=0077
WorkingDirectory={directory}/data
ExecStartPre={binary_directory}/frp-plus-server verify -c {directory}/frps.toml --plus-config {directory}/frp-plus.toml
ExecStart={binary_directory}/frp-plus-server -c {directory}/frps.toml --plus-config {directory}/frp-plus.toml
Restart=on-failure
RestartSec=5
TimeoutStopSec=10
KillSignal=SIGTERM
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths={directory}/data
RestrictSUIDSGID=true
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
'''


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest='action', required=True)
    server = commands.add_parser('server-init')
    server.add_argument('--directory', required=True)
    server.add_argument('--tls-cert', required=True)
    server.add_argument('--tls-key', required=True)
    server.add_argument('--server-id', default='default')
    server.add_argument('--bind', default='0.0.0.0')
    save = commands.add_parser('backup')
    save.add_argument('--directory', required=True)
    save.add_argument('--output', required=True)
    load = commands.add_parser('restore')
    load.add_argument('--archive', required=True)
    load.add_argument('--directory', required=True)
    unit = commands.add_parser('systemd')
    unit.add_argument('--directory', default='/opt/frp-plus')
    unit.add_argument('--binary-directory', default='/opt/frp-plus')
    unit.add_argument('--user', default='frp-plus')
    args = parser.parse_args()
    try:
        if args.action == 'systemd':
            print(systemd_unit(args.directory, args.binary_directory, args.user), end='')
        else:
            (server_init(args) if args.action == 'server-init'
             else backup(args.directory, args.output) if args.action == 'backup'
             else restore(args.archive, args.directory))
            print(f'Created private {args.action} output.')
    except (OSError, EOFError, ValueError, KeyError, TypeError, sqlite3.Error, tarfile.TarError) as exc:
        # Print the reason. Errors raised here carry fixed text or a path;
        # operating-system, parser and SQLite errors name a path, a position or a
        # field. None of them quotes a value, so no credential is printed.
        print(f'frp-plus operations failed: {type(exc).__name__}: {exc}', file=sys.stderr)
        return 1
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
