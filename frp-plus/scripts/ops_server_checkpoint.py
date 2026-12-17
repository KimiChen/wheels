"""Explicit-policy server checkpoints. Archives are data, never path authority.

The native helper proves FRP dependency closure and equivalent path relocation.
This module snapshots stopped SQLite/WAL and TSDB, and owns bounded publication.
"""
from __future__ import annotations

from contextlib import closing, contextmanager
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import selectors
import sqlite3
import stat
import subprocess
import tempfile
import time
import uuid

import ops_history
from ops_checkpoint import SERVER_KIND, check_restore_parent, relative, validate_entries, write_archive

CONTEXT_KEYS = {'kind', 'version', 'config_file', 'cwd', 'policy_digest', 'context_revision', 'database_file',
                'history_path', 'history_enabled', 'log_path', 'template_requirements', 'files'}
POLICY_KEYS = {'version', 'config_file', 'working_dir', 'roots', 'files'}
MAX_PLAN = 8 * 1024 * 1024


def encoded(value): return json.dumps(value, sort_keys=True, separators=(',', ':')).encode()
def sha(data): return hashlib.sha256(data).hexdigest()
def within(path, root): return path == root or root in path.parents
def absolute(value):
    return (isinstance(value, str) and value.startswith("/") and not value.startswith("//")
            and len(value.encode()) <= 4096 and os.path.normpath(value) == value
            and not any(ord(c) < 32 for c in value))


def maintenance(api, arguments, folder, binary):
    if binary is None: raise ValueError('explicit server backup requires a native server binary')
    process = subprocess.Popen([str(api.absolute_path(binary)), 'server-maintenance', *arguments, '--offline'], cwd=folder,
                               stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    output = bytearray(); size = 0; deadline = time.monotonic() + api.MAINTENANCE_TIMEOUT
    try:
        with selectors.DefaultSelector() as selector:
            selector.register(process.stdout, selectors.EVENT_READ, True)
            selector.register(process.stderr, selectors.EVENT_READ, False)
            while selector.get_map():
                remaining = deadline - time.monotonic()
                if remaining <= 0: raise ValueError('server maintenance exceeded time budget')
                for key, _ in selector.select(min(.2, remaining)):
                    chunk = os.read(key.fileobj.fileno(), 4096)
                    if not chunk: selector.unregister(key.fileobj); continue
                    size += len(chunk)
                    if size > 65536: raise ValueError('server maintenance exceeded output budget')
                    if key.data: output.extend(chunk)
            process.wait(timeout=max(.001, deadline - time.monotonic()))
        if process.returncode != 0 or len(output) > 8192: raise ValueError('server maintenance failed')
        result = api.strict_json(output)
        if not isinstance(result, dict) or result.get('code') != 'ok': raise ValueError('server maintenance did not confirm success')
        return result
    except subprocess.TimeoutExpired as error:
        raise ValueError('server maintenance did not complete') from error
    finally:
        if process.poll() is None: process.kill(); process.wait(timeout=5)
        process.stdout.close(); process.stderr.close()


def arguments(policy, env_file=None, source_policy=None, source_env_file=None):
    if not policy: raise ValueError('server backup requires an explicit local policy')
    out = []
    for flag, value in (('--policy', policy), ('--env-file', env_file), ('--source-policy', source_policy), ('--source-env-file', source_env_file)):
        if value is not None:
            if not isinstance(value, (str, Path)) or not str(value): raise ValueError('local inputs must be nonempty paths')
            out.extend((flag, str(Path(value).absolute())))
    return out


def context_directory(api, folder, result=None):
    api.private_directory(folder)
    raw = api.read_private(folder / 'CONTEXT.json', api.MAX_CONTEXT_FILE)
    context = api.strict_json(raw)
    if (not isinstance(context, dict) or set(context) != CONTEXT_KEYS or context['version'] != 1
            or context['kind'] != 'frp-server-context' or not absolute(context['cwd'])
            or not absolute(context['config_file']) or not absolute(context['database_file'])
            or type(context['history_enabled']) is not bool
            or any(context[key] and not absolute(context[key]) for key in ('history_path', 'log_path'))
            or context['history_enabled'] != bool(context['history_path'])
            or any(not isinstance(context[key], str) or not api.HEX_DIGEST.fullmatch(context[key]) for key in ('context_revision', 'policy_digest'))
            or not isinstance(context['template_requirements'], list)):
        raise ValueError('invalid native server context')
    policy = api.read_private(folder / 'POLICY.json', api.MAX_CONTEXT_FILE)
    if sha(policy) != context['policy_digest']: raise ValueError('native server policy digest mismatch')
    values = context['files']; seen = set(); total = 0
    if not isinstance(values, list) or not 1 <= len(values) <= 128: raise ValueError('invalid native server context files')
    payload = {'CONTEXT.json': raw, 'POLICY.json': policy}
    for index, entry in enumerate(values, 1):
        if (not isinstance(entry, dict) or set(entry) != {'path', 'payload', 'size', 'sha256', 'mtime_ns'}
                or not absolute(entry['path']) or entry['path'] in seen or entry['payload'] != f'context/f{index:06d}'
                or type(entry['size']) is not int or not 0 <= entry['size'] <= api.MAX_CONTEXT_FILE
                or type(entry['mtime_ns']) is not int or not 0 < entry['mtime_ns'] < 2**63
                or not isinstance(entry['sha256'], str) or not api.HEX_DIGEST.fullmatch(entry['sha256'])):
            raise ValueError('invalid native server dependency')
        data = api.read_private(folder / entry['payload'], api.MAX_CONTEXT_FILE)
        if len(data) != entry['size'] or sha(data) != entry['sha256']: raise ValueError('native server dependency changed')
        seen.add(entry['path']); total += len(data); payload[entry['payload']] = data
        if total > api.MAX_CONTEXT_BYTES: raise ValueError('native server context exceeds byte budget')
    if context['config_file'] not in seen: raise ValueError('native server context lacks its main configuration')
    actual = set()
    for top, dirs, files in os.walk(folder, followlinks=False):
        for name in dirs:
            path = Path(top) / name
            if path.relative_to(folder).as_posix() != 'context': raise ValueError('unexpected native context directory')
            api.private_directory(path)
        actual.update((Path(top) / name).relative_to(folder).as_posix() for name in files)
    if actual != set(payload): raise ValueError('native server context inventory mismatch')
    if result is not None and (result.get('version') != 1 or result.get('manifest_digest') != sha(raw)
            or result.get('context_revision') != context['context_revision'] or result.get('file_count') != len(values)
            or result.get('total_bytes') != total):
        raise ValueError('native server context reply mismatch')
    return context, payload


def capture(api, folder, output, binary, policy, env_file):
    result = maintenance(api, ['capture', '--config', str(folder / 'server.toml'), '--output', str(output),
                              *arguments(policy, env_file)], folder, binary)
    context, payload = context_directory(api, output, result)
    if context['cwd'] != str(folder) or context['config_file'] != str(folder / 'server.toml'):
        raise ValueError('server context differs from the selected installation')
    return context, payload


def metadata(api, folder):
    path = folder / 'installation.json'
    if not path.exists(): return None
    raw = api.read_private(path, api.MAX_CONTEXT_FILE)
    value = api.strict_json(raw)
    if value != {'format': 2, 'roles': ['server']}: raise ValueError('explicit server checkpoints require single-server installation metadata')
    return raw, path.stat().st_mtime_ns


def database_sources(api, path):
    api.check_legacy_restore(path)
    if Path(str(path) + '-journal').exists():
        raise ValueError('rollback-journal database requires prior clean shutdown')
    values = {}
    for suffix in ('', '-wal'):
        source = Path(str(path) + suffix)
        if source.exists(): values[suffix] = ops_history.disk_digest(api, source)
    if '' not in values: raise ValueError('control database is missing')
    return values


def snapshot_database(api, path, output, temporary):
    original = database_sources(api, path)
    raw = temporary / 'sqlite-source'; raw.mkdir(mode=0o700)
    for suffix, digest in original.items():
        if ops_history.disk_digest(api, Path(str(path) + suffix), raw / ('control.sqlite' + suffix)) != digest:
            raise ValueError('stopped database changed during capture')
    api.database_snapshot(raw / 'control.sqlite', output); ops_history.database_valid(api, output)
    return original


@contextmanager
def history_lease(api, path):
    """Hold the TSDB lock for the whole capture: a master that is still running holds it."""
    if path is None or not path.exists():
        yield None; return
    api.private_directory(path)
    fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY); lock = None
    try:
        lock = os.open('flock.lock', os.O_RDWR, dir_fd=fd)
        try: fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError as error: raise ValueError('history is still in use') from error
        yield fd
    finally:
        if lock is not None: os.close(lock)
        os.close(fd)


def file_entry(path, name):
    info = path.stat()
    return {'path': name, 'size': info.st_size, 'mtime_ns': info.st_mtime_ns, 'sha256': sha(path.read_bytes())}


def backup(api, folder, output, *, offline, server_binary, policy, env_file=None):
    if not offline: raise ValueError('complete server capture requires explicit --offline acknowledgement')
    folder = api.private_directory(folder); output = api.absolute_path(output); api.private_directory(output.parent)
    if output.exists() or within(output, folder): raise ValueError('backup output must be new and outside the installation')
    original_metadata = metadata(api, folder)
    with tempfile.TemporaryDirectory(prefix='.frp-server-backup-', dir=output.parent) as temp:
        temporary = Path(temp); checkpoint = temporary / 'checkpoint'; checkpoint.mkdir(mode=0o700)
        context, payload = capture(api, folder, temporary / 'captured', server_binary, policy, env_file)
        history_path = Path(context['history_path']) if context['history_enabled'] else None
        if history_path is not None and within(output, history_path): raise ValueError('backup output must be outside history')
        database = Path(context['database_file'])
        with history_lease(api, history_path) as history_fd:
            values = []
            for name, data in payload.items():
                (checkpoint / name).parent.mkdir(mode=0o700, parents=True, exist_ok=True)
                _write_file(api, checkpoint / name, data)
                entry = file_entry(checkpoint / name, name)
                source = next((v for v in context['files'] if v['payload'] == name), None)
                if source is not None: entry['mtime_ns'] = source['mtime_ns']
                values.append(entry)
            if original_metadata is not None:
                (checkpoint / 'aux').mkdir(mode=0o700); api.private(checkpoint / 'aux/installation.json', original_metadata[0].decode())
                entry = file_entry(checkpoint / 'aux/installation.json', 'aux/installation.json'); entry['mtime_ns'] = original_metadata[1]; values.append(entry)
            (checkpoint / 'control').mkdir(mode=0o700); db = checkpoint / 'control/control.sqlite'
            original_db = snapshot_database(api, database, db, temporary)
            info = db.stat(); values.append({'path': 'control/control.sqlite', 'size': info.st_size, 'mtime_ns': info.st_mtime_ns, 'sha256': ops_history.disk_digest(api, db)[-1]})
            (checkpoint / 'history').mkdir(mode=0o700)
            history_files, directories = ops_history.tree(api, history_fd, checkpoint / 'history') if history_fd is not None else ([], [])
            values += history_files
            manifest = {'version': 2, 'kind': 'frp-offline-server-checkpoint', 'checkpoint_id': str(uuid.uuid4()),
                'original_directory': str(folder), 'created_at_ms': time.time_ns() // 1_000_000, 'state': 'persisted_offline',
                'context_sha256': sha(payload['CONTEXT.json']), 'history_exists': history_fd is not None,
                'directories': directories, 'files': values}
            entries(api, manifest, folder)
            raw = encoded(manifest)
            if len(raw) > api.MAX_CONTEXT_FILE: raise ValueError('server checkpoint manifest exceeds budget')
            def before_publish():
                if history_path is not None and history_fd is None and history_path.exists():
                    raise ValueError('history appeared during stopped capture')
                again_context, again_payload = capture(api, folder, temporary / 'rechecked', server_binary, policy, env_file)
                if context != again_context or payload != again_payload or metadata(api, folder) != original_metadata or database_sources(api, database) != original_db:
                    raise ValueError('server sources changed during stopped capture')
                if history_fd is not None and ops_history.tree(api, history_fd) != (history_files, directories):
                    raise ValueError('history changed during stopped capture')
            return write_archive(api, output, temporary, SERVER_KIND, folder, raw,
                                 [(v['path'], checkpoint / v['path']) for v in values], before_publish)


def entries(api, manifest, folder):
    keys = {'version', 'kind', 'checkpoint_id', 'original_directory', 'created_at_ms', 'state', 'context_sha256', 'history_exists', 'directories', 'files'}
    if (not isinstance(manifest, dict) or set(manifest) != keys or manifest['version'] != 2
            or manifest['kind'] != 'frp-offline-server-checkpoint' or manifest['original_directory'] != str(folder)
            or not isinstance(manifest['checkpoint_id'], str) or not api.UUID.fullmatch(manifest['checkpoint_id'])
            or type(manifest['created_at_ms']) is not int or manifest['created_at_ms'] <= 0
            or manifest['state'] != 'persisted_offline' or type(manifest['history_exists']) is not bool
            or not isinstance(manifest['context_sha256'], str) or not api.HEX_DIGEST.fullmatch(manifest['context_sha256'])):
        raise ValueError('invalid version2 server checkpoint')
    def allowed(name):
        return (name in ('CONTEXT.json', 'POLICY.json', 'control/control.sqlite', 'aux/installation.json')
                or re.fullmatch(r'context/f[0-9]{6}', name) is not None
                or manifest['history_exists'] and name.startswith('history/') and relative(name[8:]) and name != 'history/flock.lock')
    values = validate_entries(api, manifest['files'], api.MAX_TOTAL, api.MAX_FILE, allowed)
    names = {v['path'] for v in values}
    if not {'CONTEXT.json', 'POLICY.json', 'control/control.sqlite'} <= names: raise ValueError('incomplete server checkpoint')
    if any(v['size'] > api.MAX_CONTEXT_FILE for v in values if not v['path'].startswith(('control/', 'history/'))):
        raise ValueError('server context payload exceeds budget')
    directories = manifest['directories']
    if (not isinstance(directories, list) or len(values) + len(directories) > api.MAX_ARCHIVE_FILES
            or any(not isinstance(d, str) or not relative(d) for d in directories) or len(set(directories)) != len(directories)
            or directories and not manifest['history_exists']): raise ValueError('invalid server history directory inventory')
    for name in [v['path'][8:] for v in values if v['path'].startswith('history/')] + directories:
        if any(str(parent) not in directories for parent in Path(name).parents if str(parent) != '.'):
            raise ValueError('incomplete server history directory inventory')
    if any('history/' + name in names for name in directories): raise ValueError('server history path collision')
    return values


def normalized_policy(api, data):
    value = api.strict_json(data)
    if (not isinstance(value, dict) or set(value) != POLICY_KEYS or value['version'] != 1
            or not absolute(value['config_file']) or not absolute(value['working_dir'])
            or not isinstance(value['roots'], list) or not isinstance(value['files'], list)):
        raise ValueError('invalid local server policy')
    seen_ids, seen_paths = set(), []
    for key in ('roots', 'files'):
        for entry in value[key]:
            if (not isinstance(entry, dict) or set(entry) != {'id', 'path'}
                    or not isinstance(entry['id'], str) or re.fullmatch(r'[a-z][a-z0-9_-]{0,31}', entry['id']) is None
                    or entry['id'] in seen_ids or not absolute(entry['path']) or entry['path'] == '/'):
                raise ValueError('invalid local server policy authorization')
            path = Path(entry['path'])
            if any(within(path, other) or within(other, path) for other in seen_paths):
                raise ValueError('overlapping local server policy authorization')
            seen_ids.add(entry['id']); seen_paths.append(path)
        value[key].sort(key=lambda entry: entry['id'])
    if not 1 <= len(value['roots']) <= 32 or len(value['files']) > 128: raise ValueError('server policy exceeds authorization budget')
    return value


def authorized(path, policy, directory=False):
    return any(within(path, Path(entry['path'])) for entry in policy['roots']) or (
        not directory and any(path == Path(entry['path']) for entry in policy['files']))


def check_input_files(api, *paths):
    return {str(Path(path).absolute()): api.read_private(Path(path).absolute(), api.MAX_CONTEXT_FILE) for path in paths if path is not None}


def _write_file(api, path, data, stamp=None):
    temporary = path.parent / ('.frp-proof-' + str(uuid.uuid4()))
    try:
        fd = os.open(temporary, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, 'wb') as output:
            output.write(data); output.flush(); os.fsync(output.fileno())
        if stamp is not None: os.utime(temporary, ns=(stamp, stamp))
        api.sync_file(temporary)
        os.link(temporary, path)
        temporary.unlink(); api.sync_directory(path.parent)
    finally:
        if temporary.exists(): temporary.unlink()


def check_archive_context(api, checkpoint, manifest, temporary):
    # Reconstitute just the helper's sealed namespace. DB/TSDB and installation
    # metadata are not native configuration inputs and cannot widen its policy.
    source = temporary / 'sealed-source'; source.mkdir(mode=0o700)
    for entry in manifest['files']:
        if entry['path'] in ('CONTEXT.json', 'POLICY.json') or entry['path'].startswith('context/'):
            raw = api.read_private(checkpoint / entry['path'], api.MAX_CONTEXT_FILE)
            if sha(raw) != entry['sha256'] or len(raw) != entry['size']: raise ValueError('sealed server context changed')
            (source / entry['path']).parent.mkdir(mode=0o700, parents=True, exist_ok=True)
            _write_file(api, source / entry['path'], raw)
    context, payload = context_directory(api, source)
    if sha(payload['CONTEXT.json']) != manifest['context_sha256'] or context['cwd'] != manifest['original_directory']:
        raise ValueError('server context identity mismatch')
    if manifest['history_exists'] and not context['history_enabled']: raise ValueError('server history presence mismatch')
    return source, context


def transform(api, checkpoint, manifest, folder, temporary, binary, policy, source_policy, env_file, source_env_file):
    if not policy or not source_policy: raise ValueError('server restoration requires both local policies')
    local_inputs = check_input_files(api, policy, source_policy, env_file, source_env_file)
    source, original = check_archive_context(api, checkpoint, manifest, temporary)
    output = temporary / 'target-context'
    result = maintenance(api, ['transform', '--checkpoint', str(source), '--manifest-digest', manifest['context_sha256'],
        '--output', str(output), *arguments(policy, env_file, source_policy, source_env_file)], temporary, binary)
    context, payload = context_directory(api, output, result)
    if check_input_files(api, policy, source_policy, env_file, source_env_file) != local_inputs:
        raise ValueError('local server authorization inputs changed')
    local = normalized_policy(api, local_inputs[str(Path(policy).absolute())])
    if normalized_policy(api, payload['POLICY.json']) != local or context['cwd'] != str(folder) or context['config_file'] != str(folder / 'server.toml'):
        raise ValueError('transformed server context differs from local authorization')
    for entry in context['files']:
        if not authorized(Path(entry['path']), local): raise ValueError('native target dependency is unauthorized')
    if not authorized(Path(context['database_file']), local): raise ValueError('native target database is unauthorized')
    if context['history_enabled'] and not authorized(Path(context['history_path']), local, True):
        raise ValueError('native target history is unauthorized')
    if original['history_enabled'] != context['history_enabled']: raise ValueError('native target history behavior changed')
    return context, payload, local


def mkdir_authorized(api, path, policy):
    if path.exists(): check_restore_parent(path); return
    if not authorized(path, policy, True): raise ValueError('creating target directory is not authorized')
    mkdir_authorized(api, path.parent, policy)
    path.mkdir(mode=0o700); api.sync_directory(path.parent)


def file_state(api, path, maximum):
    if not path.exists(): return None
    if stat.S_IMODE(path.stat().st_mode) != 0o600: raise ValueError('server target file is not private')
    result = ops_history.disk_digest(api, path)
    if result[2] > maximum: raise ValueError('server target file exceeds budget')
    return {'size': result[2], 'sha256': result[4], 'mtime_ns': result[3]}


def desired(entry): return {key: entry[key] for key in ('size', 'sha256', 'mtime_ns')}


def atomic_copy(api, source, target, entry):
    check_restore_parent(target.parent)
    current = file_state(api, target, api.MAX_FILE)
    if current is not None:
        if current != desired(entry): raise ValueError('server target content or modification time changed')
        return
    temporary = target.parent / ('.frp-write-' + str(uuid.uuid4()))
    source_fd = os.open(source, os.O_RDONLY)
    destination_fd = os.open(temporary, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    try:
        digest, size = hashlib.sha256(), 0; deadline = time.monotonic() + 60
        while chunk := os.read(source_fd, 65536):
            size += len(chunk); digest.update(chunk)
            if size > entry['size'] or time.monotonic() > deadline: raise ValueError('server staged payload exceeded bounds')
            view = memoryview(chunk)
            while view: view = view[os.write(destination_fd, view):]
        if size != entry['size'] or digest.hexdigest() != entry['sha256']: raise ValueError('server staged payload changed')
        os.utime(destination_fd, ns=(entry['mtime_ns'], entry['mtime_ns'])); os.fsync(destination_fd)
        os.link(temporary, target); temporary.unlink(); api.sync_directory(target.parent)
        if file_state(api, target, api.MAX_FILE) != desired(entry): raise ValueError('server publication changed')
    finally:
        os.close(source_fd); os.close(destination_fd)
        if temporary.exists(): temporary.unlink()


def plan_lock(api, folder, checkpoint_id):
    path = folder.parent / ('.frp-server-restore-' + checkpoint_id)
    if not path.exists(): path.mkdir(mode=0o700); api.sync_directory(path.parent)
    api.private_directory(path)
    lock = os.open(path / '.lock', os.O_RDWR | os.O_CREAT, 0o600)
    try: fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError as error: os.close(lock); raise ValueError('server restore is already running') from error
    return path, lock


def publish_directory(source, target):
    """Atomic directory publication with no replacement, including empty dirs."""
    import ctypes
    import sys
    library = ctypes.CDLL(None, use_errno=True)
    if sys.platform == 'darwin':
        call = library.renamex_np; call.argtypes = [ctypes.c_char_p, ctypes.c_char_p, ctypes.c_uint]
        status = call(os.fsencode(source), os.fsencode(target), 4)  # RENAME_EXCL
    elif sys.platform.startswith('linux') and hasattr(library, 'renameat2'):
        call = library.renameat2; call.argtypes = [ctypes.c_int, ctypes.c_char_p, ctypes.c_int, ctypes.c_char_p, ctypes.c_uint]
        status = call(-100, os.fsencode(source), -100, os.fsencode(target), 1)  # AT_FDCWD, RENAME_NOREPLACE
    else: raise ValueError('atomic no-replace directory publication is unavailable')
    if status != 0: raise OSError(ctypes.get_errno(), 'atomic server publication failed')


def verify_tree(api, root, files, directories, *, complete=False, allow_lock=False):
    expected = {str(Path(value['target']).relative_to(root)): desired(value) for value in files if within(Path(value['target']), root)}
    allowed_dirs = set(directories)
    for name in expected:
        allowed_dirs.update(str(p) for p in Path(name).parents if str(p) != '.')
    observed = set()
    if not root.exists():
        if complete: raise ValueError('server target tree is missing')
        return
    api.private_directory(root)
    for top, dirs, names in os.walk(root, followlinks=False):
        for name in dirs:
            path = Path(top) / name; rel = path.relative_to(root).as_posix()
            if rel not in allowed_dirs: raise ValueError('unexpected server target directory')
            api.private_directory(path)
        for name in names:
            path = Path(top) / name; rel = path.relative_to(root).as_posix()
            if allow_lock and rel == 'flock.lock':
                if file_state(api, path, 1024) is None: raise ValueError('server target lock is missing')
                continue
            if rel not in expected or file_state(api, path, api.MAX_FILE) != expected[rel]:
                raise ValueError('unexpected or changed server target file')
            observed.add(rel)
    if complete and observed != set(expected): raise ValueError('server target tree is incomplete')
    if complete and any(not (root / name).is_dir() for name in allowed_dirs): raise ValueError('server target directories are incomplete')


def restore(api, checkpoint, manifest, folder, *, offline, server_binary, policy, source_policy,
            env_file=None, source_env_file=None, hook=None):
    if not offline: raise ValueError('server restoration requires explicit --offline acknowledgement')
    folder = api.absolute_path(folder)
    entries(api, manifest, Path(manifest['original_directory']))
    raw_manifest = api.read_private(checkpoint / 'SERVER.json', api.MAX_CONTEXT_FILE)
    if api.strict_json(raw_manifest) != manifest: raise ValueError('staged server manifest changed')
    archive_digest = sha(raw_manifest)
    lock = None
    try:
        check_restore_parent(folder.parent)
        with tempfile.TemporaryDirectory(prefix='.frp-server-transform-', dir=folder.parent) as temporary:
            temporary = Path(temporary)
            target, payload, authorization = transform(api, checkpoint, manifest, folder, temporary, server_binary,
                                                       policy, source_policy, env_file, source_env_file)
            database = Path(target['database_file']); history = Path(target['history_path']) if target['history_enabled'] else None
            gate = Path(str(database) + '.restore-gate.json')
            plan_path = folder.parent / ('.frp-server-restore-' + manifest['checkpoint_id'])
            if folder.exists() and not (plan_path / 'PLAN.json').exists(): raise ValueError('move the stopped master aside before restoration')
            plan_path, lock = plan_lock(api, folder, manifest['checkpoint_id'])
            existing = api.strict_json(api.read_private(plan_path / 'PLAN.json', MAX_PLAN)) if (plan_path / 'PLAN.json').exists() else None
            if existing is not None and (not isinstance(existing, dict) or set(existing) != {'version', 'checkpoint_id', 'manifest_digest', 'target', 'context_revision', 'policy_sha256', 'entries', 'directories', 'history_path', 'history_exists'}):
                raise ValueError('invalid durable server restore plan')
            files = []; sources = {}
            def add(path, source, entry, kind):
                if any(value['target'] == str(path) for value in files): raise ValueError('server target path collision')
                files.append({'target': str(path), 'kind': kind, **desired(entry)}); sources[str(path)] = source
            for entry in target['files']:
                source = temporary / 'target-context' / entry['payload']
                add(Path(entry['path']), source, entry, 'context')
            manifest_entries = {value['path']: value for value in manifest['files']}
            if 'aux/installation.json' in manifest_entries:
                meta = api.read_private(checkpoint / 'aux/installation.json', api.MAX_CONTEXT_FILE)
                if api.strict_json(meta) != {'format': 2, 'roles': ['server']}: raise ValueError('invalid archived server installation metadata')
                add(folder / 'installation.json', checkpoint / 'aux/installation.json', manifest_entries['aux/installation.json'], 'context')
            add(database, checkpoint / 'control/control.sqlite', manifest_entries['control/control.sqlite'], 'database')
            if not authorized(database, authorization) or (history is not None and not authorized(history, authorization, True)):
                raise ValueError('server data destination is unauthorized')
            if any(Path(value['target']) == gate or (history is not None and within(Path(value['target']), history)) for value in files):
                raise ValueError('server data paths overlap ordinary dependencies')
            if history is not None and (within(database, history) or within(history, database)):
                raise ValueError('server data paths overlap')
            for name, entry in manifest_entries.items():
                if name.startswith('history/'):
                    if history is None: raise ValueError('archived history lacks an authorized target')
                    add(history / name[8:], checkpoint / name, entry, 'history')
            files.sort(key=lambda value: value['target'])
            directory_paths = {str(folder)}
            if history is not None and manifest['history_exists']:
                directory_paths.add(str(history)); directory_paths.update(str(history / name) for name in manifest['directories'])
            for value in files:
                parent = Path(value['target']).parent
                while parent != folder.parent and (within(parent, folder) or authorized(parent, authorization, True)):
                    directory_paths.add(str(parent)); parent = parent.parent
            plan = {'version': 1, 'checkpoint_id': manifest['checkpoint_id'], 'manifest_digest': archive_digest,
                'target': str(folder), 'context_revision': target['context_revision'], 'policy_sha256': target['policy_digest'],
                'entries': files, 'directories': sorted(directory_paths),
                'history_path': str(history) if history is not None else '', 'history_exists': manifest['history_exists']}
            if len(encoded(plan)) > MAX_PLAN: raise ValueError('server restore plan exceeds budget')
            if existing is not None and existing != plan: raise ValueError('server restore plan or local authorization changed')
            if existing is None:
                if folder.exists(): raise ValueError('server target installation already exists')
                for path in (database, gate, *(Path(str(database) + suffix) for suffix in ('-wal', '-shm', '-journal'))):
                    if path.exists(): raise ValueError('server target database or sidecar already exists')
                if history is not None and history.exists(): raise ValueError('server target history already exists')
                for value in files:
                    path = Path(value['target'])
                    if within(path, folder) or value['kind'] != 'context': continue
                    current = file_state(api, path, api.MAX_FILE)
                    if current is not None and current != desired(value): raise ValueError('shared dependency differs from archived bytes, mode or mtime')
                _write_file(api, plan_path / 'PLAN.json', encoded(plan)); existing = plan
            if hook: hook('plan_persisted')
            stage = folder if folder.exists() else plan_path / 'installation'
            if not stage.exists(): stage.mkdir(mode=0o700); api.sync_directory(stage.parent)
            api.private_directory(stage)
            def staged(path): return stage / path.relative_to(folder) if within(path, folder) else path
            # DB sidecars are never supplied by an archive. They must stay absent
            # throughout publication; a new native startup would violate offline.
            def check_data_sidecars():
                for suffix in ('-wal', '-shm', '-journal'):
                    value = staged(Path(str(database) + suffix))
                    if value.exists(): raise ValueError('database sidecar appeared during offline restoration')
            check_data_sidecars()
            stage_files = [{**value, 'target': str(staged(Path(value['target'])))} for value in files]
            main_dirs = [str(staged(Path(name)).relative_to(stage)) for name in plan['directories'] if Path(name) != folder and within(Path(name), folder)]
            verify_tree(api, stage, stage_files, main_dirs)
            if history is not None and not within(history, folder) and history.exists():
                verify_tree(api, history, files, manifest['directories'], allow_lock=True)
            for name in sorted(directory_paths, key=lambda name: (len(Path(name).parts), name)):
                path = Path(name); destination = staged(path)
                if within(path, folder):
                    if not destination.exists(): destination.mkdir(mode=0o700); api.sync_directory(destination.parent)
                    api.private_directory(destination)
                else: mkdir_authorized(api, destination, authorization)
            # Exact-file authorization never grants mkdir to its parent.
            for value in files:
                mkdir_authorized(api, staged(Path(value['target'])).parent, authorization)
            ordered = sorted(files, key=lambda value: (value['kind'] == 'database', value['target']))
            for value in ordered:
                check_data_sidecars()
                destination = staged(Path(value['target']))
                atomic_copy(api, sources[value['target']], destination, value)
                if hook: hook('target:' + value['kind'])
            verify_tree(api, stage, stage_files, main_dirs, complete=True)
            if history is not None and not within(history, folder) and manifest['history_exists']:
                verify_tree(api, history, files, manifest['directories'], complete=True, allow_lock=True)
            ops_history.database_valid(api, staged(database))
            check_data_sidecars()
            if hook: hook('before_publish')
            if stage != folder:
                publish_directory(stage, folder); api.sync_directory(folder.parent)
            completed = {'version': 1, 'checkpoint_id': manifest['checkpoint_id'], 'manifest_digest': archive_digest, 'state': 'installed'}
            if not (plan_path / 'PUBLISHED.json').exists(): _write_file(api, plan_path / 'PUBLISHED.json', encoded(completed))
            elif api.strict_json(api.read_private(plan_path / 'PUBLISHED.json', 8192)) != completed: raise ValueError('server publication receipt changed')
            return {'code': 'ok', 'checkpoint_id': manifest['checkpoint_id'], 'state': 'installed', 'restart_required': True}
    finally:
        if lock is not None: os.close(lock)
