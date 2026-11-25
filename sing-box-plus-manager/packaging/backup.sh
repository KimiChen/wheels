#!/bin/sh
# 一致性备份；以 proxy-manager 用户运行。需要 Python >= 3.11（tomllib）。
# Rust 负责 VACUUM INTO 和账本核验；本包装负责空间、锁、压缩及保留。
# 完整备份名只在核验成功后出现；恢复 .db.gz 前先 gzip -dc 到独立文件再 ledger verify。
# BACKUP_PREFLIGHT_ONLY=1 只输出空间快照，不写文件；默认保留 14 份/20 GiB、服务预留 2 GiB。
exec python3 - <<'PY'
import fcntl
import gzip
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import sys
import time
import tomllib

os.umask(0o077)
config = Path(os.environ.get('DB_CONFIG', '/etc/proxy-manager'))
dest = Path(os.environ.get('DEST', '/var/backups/proxy-manager'))
manager = os.environ.get('MANAGER_BIN', '/usr/local/bin/proxy-manager')
keep = int(os.environ.get('KEEP', '14'))
budget = int(os.environ.get('BUDGET', '21474836480'))
reserve = int(os.environ.get('RESERVE_BYTES', '2147483648'))
minimum = int(os.environ.get('MIN_KEEP', '1'))
headroom = int(os.environ.get('BACKUP_HEADROOM_BYTES', '0'))
prune_before = os.environ.get('PRUNE_BEFORE_BACKUP', '0')
# 每次最多喂 gzip 1 MiB，2 MiB 覆盖该块最坏输出及压缩器/文件缓冲、尾部。
# 逐块守住服务余量，不能要求流式压缩一开始就备齐整份不可压缩副本的空间。
GZIP_WRITE_HEADROOM = 2 * 1024 * 1024
if keep < 1 or budget < 1 or reserve < 0:
    sys.exit('KEEP/BUDGET 必须为正，RESERVE_BYTES 不得为负')
if not 1 <= minimum <= keep or headroom < 0 or prune_before not in ('0', '1'):
    sys.exit('要求 1 <= MIN_KEEP <= KEEP、BACKUP_HEADROOM_BYTES >= 0、PRUNE_BEFORE_BACKUP 为 0/1')
# 接受历史秒级名称和本版带 PID 的名称；不把旁边的手工备份算作可删对象。
completed = re.compile(r'proxy-manager\.\d{8}T\d{6}Z(?:-\d+)?\.db(?:\.gz)?\Z')
pending = set()
child = None


def interrupt(signum, _frame):
    raise InterruptedError(f'收到信号 {signum}')


for sig in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
    signal.signal(sig, interrupt)


def sync_dir():
    fd = os.open(dest, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def backups():
    return sorted((p for p in dest.iterdir()
                   if completed.fullmatch(p.name) and not p.is_symlink() and p.is_file()),
                  key=lambda p: (p.stat().st_mtime_ns, p.name), reverse=True)


def require_space(additional, purpose):
    free = shutil.disk_usage(dest).free
    required = additional + reserve
    if free < required:
        raise RuntimeError(f'{purpose}空间不足：可用 {free}，需 {required} 字节'
                           f'（含服务预留 {reserve}）；保留已有有效备份')


def gzip_bound(size):
    # gzip 最坏膨胀远小于 1%；另留 1 MiB，不能按历史压缩比估算空间。
    return size + size // 100 + 1024 * 1024


def occupied(path):
    return path.exists() or path.is_symlink()


def source_estimate(source_db):
    wal = Path(str(source_db) + '-wal')
    size = source_db.stat().st_size + (wal.stat().st_size if wal.exists() else 0)
    # VACUUM 阶段的输出估计，包含源库/WAL 与增长余量。
    return size + size // 10 + 1024 * 1024


def compress(path):
    target = path.with_name(path.name + '.gz')
    temporary = target.with_name(target.name + f'.partial-{os.getpid()}')
    if occupied(temporary):
        raise RuntimeError(f'拒绝覆盖已有文件：{temporary}')
    before = path.stat()
    if occupied(target):
        # 上次可能在 gzip 原子改名后、删除原文件前中断。完整比对后完成此步骤，
        # 不能因两份都安全落盘就永远阻止后续备份，也不能盲信同名 .gz。
        if target.is_symlink() or not target.is_file():
            raise RuntimeError(f'压缩目标不是普通文件：{target}')
        with path.open('rb') as source, gzip.open(target, 'rb') as restored:
            while True:
                original = source.read(1024 * 1024)
                if original != restored.read(1024 * 1024):
                    raise RuntimeError(f'已有压缩文件与原文件不一致：{target}')
                if not original:
                    break
        after = path.stat()
        if (before.st_ino, before.st_size, before.st_mtime_ns) != (
                after.st_ino, after.st_size, after.st_mtime_ns):
            raise RuntimeError(f'核对期间原备份发生变化：{path}')
        os.utime(target, ns=(before.st_atime_ns, before.st_mtime_ns))
        with target.open('rb') as packed:
            os.fsync(packed.fileno())
        sync_dir()
        path.unlink()
        sync_dir()
        print(f'已有等价压缩副本，完成中断的替换：{target}', flush=True)
        return target
    require_space(GZIP_WRITE_HEADROOM, '开始压缩备份')
    pending.add(temporary)
    digest = hashlib.sha256()
    with path.open('rb') as source, temporary.open('xb') as raw:
        with gzip.GzipFile(filename='', mode='wb', compresslevel=1, fileobj=raw, mtime=0) as packed:
            while chunk := source.read(1024 * 1024):
                require_space(GZIP_WRITE_HEADROOM, '继续压缩备份')
                digest.update(chunk)
                packed.write(chunk)
            require_space(GZIP_WRITE_HEADROOM, '完成压缩备份')
        raw.flush()
        os.fsync(raw.fileno())
    actual = hashlib.sha256()
    size = 0
    # 读到 EOF 同时验证 gzip CRC，并核对解压内容的长度和 SHA-256。
    with gzip.open(temporary, 'rb') as unpacked:
        while chunk := unpacked.read(1024 * 1024):
            actual.update(chunk)
            size += len(chunk)
    after = path.stat()
    if (size != before.st_size or actual.digest() != digest.digest()
            or (before.st_ino, before.st_size, before.st_mtime_ns)
            != (after.st_ino, after.st_size, after.st_mtime_ns)):
        raise RuntimeError(f'压缩校验不一致：{path}；保留原文件')
    os.utime(temporary, ns=(before.st_atime_ns, before.st_mtime_ns))
    os.rename(temporary, target)
    pending.remove(temporary)
    sync_dir()  # 压缩文件持久化后，才移除已校验的原文件。
    path.unlink()
    sync_dir()
    print(f'压缩并校验完成：{target}（{target.stat().st_size} 字节）', flush=True)
    return target


def rotate():
    files = backups()
    total = sum(p.stat().st_size for p in files)
    while len(files) > minimum and (len(files) > keep or total > budget):
        old = files.pop()
        size = old.stat().st_size
        old.unlink()
        total -= size
        print(f'清掉旧备份：{old}', flush=True)
    sync_dir()
    if total > budget:
        print(f'保留的 {len(files)} 份备份共 {total} 字节仍超预算 {budget}；保留并提示人工检查',
              file=sys.stderr, flush=True)


try:
    with (config / 'server.toml').open('rb') as source_config:
        source_db = Path(tomllib.load(source_config)['storage']['path'])
    if not source_db.is_file():
        raise RuntimeError(f'源数据库不存在：{source_db}')
    if os.environ.get('BACKUP_PREFLIGHT_ONLY') == '1':
        # 此分支连锁文件、目录权限也不改；现场验收无需再跑一次大备份。
        volume = dest
        while not volume.exists():
            volume = volume.parent
        estimate = source_estimate(source_db)
        print(json.dumps({
            'source_db': str(source_db), 'destination': str(dest),
            'available_bytes': shutil.disk_usage(volume).free,
            'reserve_bytes': reserve,
            'required_before_backup_bytes': estimate + headroom + reserve,
            'required_before_compression_bytes': GZIP_WRITE_HEADROOM + reserve,
            'theoretical_new_backup_peak_bytes': estimate + gzip_bound(estimate) + reserve,
            'retention': {'keep': keep, 'minimum': minimum, 'budget_bytes': budget,
                          'prune_before_backup': prune_before == '1'},
            'backup_headroom_bytes': headroom,
            'existing_uncompressed': [
                {'path': str(p), 'compression_required_bytes': GZIP_WRITE_HEADROOM + reserve}
                for p in backups() if p.suffix == '.db'
            ] if dest.exists() else [],
            'note': '按阶段检查启动门槛；理论峰值仅供容量规划，压缩过程中逐块守住服务预留',
        }, ensure_ascii=False))
        sys.exit(0)
    dest.mkdir(mode=0o700, parents=True, exist_ok=True)
    os.chmod(dest, 0o700)
    lock = (dest / '.backup.lock').open('a')
    try:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        raise RuntimeError('已有备份任务运行，本次退出') from None

    # 将旧版已经核验通过的 .db 转成压缩副本，减少后续备份的磁盘峰值。
    # 不提前删除任何一份旧备份；本轮失败仍保留此前的恢复点。
    for old in backups():
        if old.suffix == '.db':
            compress(old)

    # 显式启用时，先执行同一保留策略，避免「空间不足 → 新备份失败 → 永远不轮换」。
    # 无论后续备份是否成功，都保留至少 MIN_KEEP 个最近恢复点；不足时不补删。
    # 默认仍只在新备份成功后轮换。启用前应确认保留数量及异地归档。
    if prune_before == '1':
        rotate()

    # 先为 VACUUM 输出及增长留足空间；后续 gzip 按块检查，空间不足即删除压缩
    # 临时文件、保留已核验的原始备份。预检不能保证别的服务不继续用盘。
    estimate = source_estimate(source_db)
    require_space(estimate + headroom, '生成新备份')
    stamp = time.strftime('%Y%m%dT%H%M%SZ', time.gmtime())
    output = dest / f'proxy-manager.{stamp}-{os.getpid()}.db'
    partial = output.with_suffix('.partial')
    sidecars = [Path(str(partial) + suffix) for suffix in ('-journal', '-wal', '-shm')]
    candidates = [output, Path(str(output) + '.gz'), partial] + sidecars
    if any(occupied(p) for p in candidates):
        raise RuntimeError('本次备份文件名冲突，拒绝覆盖')
    # Rust 失败可能留下这些 SQLite 临时产物；只清理本次精确路径。
    pending.update([partial] + sidecars)
    child = subprocess.Popen([manager, 'ledger', 'backup', '--config-dir', str(config),
                              '--out', str(output)])
    status = child.wait()
    child = None
    if status:
        raise RuntimeError(f'账本备份/核验失败，退出码 {status}')
    if not output.is_file() or output.is_symlink():
        raise RuntimeError('备份命令成功但没有生成有效的普通文件')
    # output 已通过 Rust 的完整账本核验；压缩失败也不能删除它。
    compress(output)
    rotate()
    print('备份完成', flush=True)
except Exception as error:
    print(f'备份失败：{error}', file=sys.stderr, flush=True)
    sys.exit(1)
finally:
    # 信号处理先终止并收回子进程，避免清理后仍有 VACUUM 在写文件。
    if child is not None and child.poll() is None:
        child.terminate()
        try:
            child.wait(timeout=10)
        except subprocess.TimeoutExpired:
            child.kill()
            child.wait()
    for path in pending:
        try:
            path.unlink(missing_ok=True)
        except OSError as error:
            print(f'未能清理本次临时文件 {path}：{error}', file=sys.stderr)
PY
