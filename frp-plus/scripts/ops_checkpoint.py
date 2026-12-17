"""Indexed format4 packaging for offline server checkpoints."""
from __future__ import annotations

import hashlib
import io
import json
import os
from pathlib import Path, PurePosixPath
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


def extract(api, fd, folder, destination, entries):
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
                or envelope['original_directory'] != str(folder) or type(envelope['created_at_ms']) is not int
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
        values = entries(api, manifest, folder)
        if len(values) + 1 != envelope['payload_count']:
            raise ValueError('indexed payload count mismatch')
        api.private(destination / 'SERVER.json', raw.decode('utf-8'))
        for index, entry in enumerate(values, 1):
            member = next_member(f'payload/{index:06d}', entry['size'])
            if member.size != entry['size']:
                raise ValueError('indexed payload size mismatch')
            target = destination / entry['path']
            cursor = destination
            for part in PurePosixPath(entry['path']).parts[:-1]:
                cursor /= part; cursor.mkdir(mode=0o700, exist_ok=True)
            digest = hashlib.sha256()
            output_fd = os.open(target, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
            with os.fdopen(output_fd, 'wb') as output, archive.extractfile(member) as source:
                while chunk := source.read(65536): digest.update(chunk); output.write(chunk)
                output.flush(); os.fsync(output.fileno())
            if digest.hexdigest() != entry['sha256']:
                raise ValueError('indexed payload checksum mismatch')
        if archive.next() is not None:
            raise ValueError('unexpected indexed payload')
    return manifest


def check_restore_parent(path):
    """A root-owned /var/lib is a fine parent. One that group or others can write to is a deployment mistake."""
    if not path.is_dir() or path.stat().st_mode & 0o022:
        raise ValueError('restore parent must be a directory without group/world write permission')


def restore(api, fd, folder, *, offline):
    if not offline:
        raise ValueError('indexed restoration requires offline acknowledgement')
    folder = api.absolute_path(folder)
    check_restore_parent(folder.parent)
    with tempfile.TemporaryDirectory(prefix='.frp-indexed-', dir=folder.parent) as temporary:
        checkpoint = Path(temporary)
        checkpoint.chmod(0o700)
        import ops_history
        manifest = extract(api, fd, folder, checkpoint, ops_history.entries)
        return ops_history.restore(api, checkpoint, manifest, folder)
