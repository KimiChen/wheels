"""Indexed format4 packaging for offline server checkpoints."""
from __future__ import annotations

from contextlib import contextmanager
import hashlib
import io
import json
import os
from pathlib import Path, PurePosixPath
import stat
import tarfile
import tempfile
import time

SERVER_KIND = 'frp-offline-server'


def relative(name):
    return (isinstance(name, str) and bool(name) and len(name.encode()) <= 4096
            and not name.startswith('/') and str(PurePosixPath(name)) == name
            and '\\' not in name and not any(ord(c) < 32 for c in name)
            and len(name.split('/')) <= 32
            and all(p not in ('', '.', '..') and not p.startswith('.txn-') and len(p.encode()) <= 255
                    for p in name.split('/')))


def validate_entries(api, values, maximum, maximum_file, allowed):
    if not isinstance(values, list) or not 1 <= len(values) <= api.MAX_ARCHIVE_FILES:
        raise ValueError('invalid checkpoint inventory')
    seen, total = set(), 0
    for value in values:
        if (not isinstance(value, dict) or set(value) != {'path', 'size', 'sha256', 'mtime_ns'}
                or not relative(value['path']) or not allowed(value['path']) or value['path'] in seen
                or type(value['size']) is not int or not 0 <= value['size'] <= maximum_file
                or type(value['mtime_ns']) is not int or not 0 < value['mtime_ns'] < 2**63
                or not isinstance(value['sha256'], str) or not api.HEX_DIGEST.fullmatch(value['sha256'])):
            raise ValueError('invalid checkpoint file')
        total += value['size']
        if total > maximum:
            raise ValueError('checkpoint exceeds byte budget')
        seen.add(value['path'])
    return values


def write_archive(api, output, temporary, kind, folder, manifest, payload, before_publish=None):
    envelope = {'format': 4, 'kind': kind, 'original_directory': str(folder),
                'manifest_sha256': hashlib.sha256(manifest).hexdigest(), 'created_at_ms': time.time_ns() // 1_000_000,
                'payload_count': len(payload) + 1}
    staged = temporary / 'backup.tar.gz'
    api.private(staged, '')
    with tarfile.open(staged, 'w:gz', format=tarfile.USTAR_FORMAT) as archive:
        header = json.dumps(envelope, sort_keys=True, separators=(',', ':')).encode()
        def add(name, data):
            info = tarfile.TarInfo(name); info.mode = 0o600
            if isinstance(data, Path):
                info.size = data.stat().st_size
                with data.open('rb') as source: archive.addfile(info, source)
            else:
                info.size = len(data); archive.addfile(info, io.BytesIO(data))
        add('BACKUP.json', header)
        add('payload/000000', manifest)
        for index, (_, data) in enumerate(payload, 1): add(f'payload/{index:06d}', data)
    api.sync_file(staged)
    if before_publish is not None: before_publish()
    # O_EXCL publication; no overwrite of an existing completed archive.
    os.link(staged, output); api.sync_directory(output.parent)
    return output


def extract(api, fd, folder, destination, resolve, *, allow_server_relocation=False):
    """Read strict sequential numbered payloads; source names never enter tar headers."""
    with api.read_archive(fd, api.MAX_TOTAL + 2 * api.MAX_CONTEXT_FILE) as archive:
        def next_member(name, limit):
            member = archive.next()
            if (member is None or member.name != name or not member.isfile() or member.mode != 0o600
                    or not 0 <= member.size <= limit):
                raise ValueError('invalid indexed backup inventory')
            return member
        first = next_member('BACKUP.json', api.MAX_CONTEXT_FILE)
        with archive.extractfile(first) as source: envelope = api.strict_json(source.read(api.MAX_CONTEXT_FILE + 1))
        if (not isinstance(envelope, dict) or set(envelope) != {'format', 'kind', 'original_directory', 'manifest_sha256', 'created_at_ms', 'payload_count'}
                or envelope['format'] != 4 or envelope['kind'] != SERVER_KIND
                or not absolute(envelope['original_directory'])
                or (envelope['original_directory'] != str(folder) and not allow_server_relocation) or type(envelope['created_at_ms']) is not int
                or envelope['created_at_ms'] <= 0 or type(envelope['payload_count']) is not int
                or not 2 <= envelope['payload_count'] <= api.MAX_ARCHIVE_FILES + 1
                or not isinstance(envelope['manifest_sha256'], str) or not api.HEX_DIGEST.fullmatch(envelope['manifest_sha256'])):
            raise ValueError('indexed restore requires the original installation directory')
        first = next_member('payload/000000', api.MAX_CONTEXT_FILE)
        with archive.extractfile(first) as source: raw = source.read(api.MAX_CONTEXT_FILE + 1)
        if hashlib.sha256(raw).hexdigest() != envelope['manifest_sha256']:
            raise ValueError('indexed manifest mismatch')
        manifest = api.strict_json(raw)
        if not isinstance(manifest, dict):
            raise ValueError('invalid indexed manifest')
        if allow_server_relocation and (envelope['kind'] != SERVER_KIND or manifest.get('version') != 2):
            raise ValueError('explicit server policies require version2 server checkpoint')
        if envelope['kind'] == SERVER_KIND and manifest.get('version') == 2 and not allow_server_relocation:
            raise ValueError('version2 server restoration requires local policies and server binary')
        name, values = resolve(envelope['kind'], manifest)
        if len(values) + 1 != envelope['payload_count']:
            raise ValueError('indexed payload count mismatch')
        api.private(destination / name, raw.decode('utf-8'))
        for index, entry in enumerate(values, 1):
            member = next_member(f'payload/{index:06d}', entry['size'])
            if member.size != entry['size']:
                raise ValueError('indexed payload size mismatch')
            target = destination / entry['path']
            cursor = destination
            for part in PurePosixPath(entry['path']).parts[:-1]:
                cursor /= part; cursor.mkdir(mode=0o700, exist_ok=True)
            digest = hashlib.sha256()
            output_fd = os.open(target, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
            with os.fdopen(output_fd, 'wb') as output, archive.extractfile(member) as source:
                while chunk := source.read(65536): digest.update(chunk); output.write(chunk)
                output.flush(); os.fsync(output.fileno())
            if digest.hexdigest() != entry['sha256']:
                raise ValueError('indexed payload checksum mismatch')
        if archive.next() is not None:
            raise ValueError('unexpected indexed payload')
    return envelope, manifest


def trusted_restore_parent(info, uid):
    return (stat.S_ISDIR(info.st_mode) and info.st_uid in (0, uid)
            and not info.st_mode & 0o022)


@contextmanager
def restore_parent(api, path):
    """A root-owned /var/lib is safe; extraction itself remains private."""
    path = api.path_without_links(path)
    parent_fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        before = os.fstat(parent_fd)
        if not trusted_restore_parent(before, os.geteuid()):
            raise ValueError('restore parent must have a trusted owner and no group/world write permission')
        def check():
            named = api.path_without_links(path).stat()
            pinned = os.fstat(parent_fd)
            identity = lambda value: (value.st_dev, value.st_ino, value.st_uid, stat.S_IMODE(value.st_mode))
            if identity(named) != identity(before) or identity(pinned) != identity(before):
                raise ValueError('restore parent changed during extraction')
        check()
        yield check
        check()
    finally:
        os.close(parent_fd)


def restore(api, fd, folder, *, offline, policy=None, source_policy=None, env_file=None, source_env_file=None, server_binary=None):
    if not offline:
        raise ValueError('indexed restoration requires offline acknowledgement')
    if bool(policy) != bool(source_policy) or (env_file or source_env_file) and not policy:
        raise ValueError('explicit restoration requires both local policies')
    if bool(server_binary) != bool(policy):
        raise ValueError('server restoration requires one server binary and both local policies')
    folder = api.path_without_links(folder)
    with restore_parent(api, folder.parent) as check_parent, tempfile.TemporaryDirectory(prefix='.frp-indexed-', dir=folder.parent) as temporary:
        checkpoint = Path(temporary)
        checkpoint.chmod(0o700)
        def resolve(kind, manifest):
            if manifest.get('version') == 2:
                from ops_server_checkpoint import entries as server_entries
                return 'SERVER.json', server_entries(api, manifest, Path(manifest['original_directory']))
            from ops_history import entries as server_entries
            return 'SERVER.json', server_entries(api, manifest, folder)
        _, manifest = extract(api, fd, folder, checkpoint, resolve, allow_server_relocation=server_binary is not None)
        check_parent()
        if manifest['version'] == 2:
            from ops_server_checkpoint import restore as explicit_server_restore
            return explicit_server_restore(api, checkpoint, manifest, folder, offline=offline, server_binary=server_binary,
                policy=policy, source_policy=source_policy, env_file=env_file, source_env_file=source_env_file)
        from ops_history import restore as server_restore
        return server_restore(api, checkpoint, manifest, folder)


def absolute(value):
    return (isinstance(value, str) and len(value.encode()) <= 4096 and value.startswith('/')
            and not value.startswith('//')
            and str(PurePosixPath(value)) == value and not any(ord(c) < 32 for c in value)
            and '..' not in PurePosixPath(value).parts)
