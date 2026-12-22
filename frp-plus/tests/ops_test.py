"""Exercise WAL-aware backups, restore checks and installation configuration."""
import argparse
import io
import json
import os
from pathlib import Path
import shutil
import sqlite3
import subprocess
import sys
import tarfile
import tempfile
import tomllib
import unittest
from contextlib import closing
from unittest import mock

SCRIPTS = Path(__file__).resolve().parents[1] / 'scripts'
sys.path.insert(0, str(SCRIPTS))
import frp
import ops
import local


class OpsTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.root = Path(self.temporary.name).resolve()
        self.runtime = self.root / 'runtime'
        local.initialize(self.runtime, plain_http=True, config=local.settings(self.root, {}))
        self.backups = self.root / 'backups'
        self.backups.mkdir(mode=0o700)

    def tearDown(self):
        self.temporary.cleanup()

    def test_restore_keeps_client_events(self):
        with closing(sqlite3.connect(self.runtime / 'data/control.sqlite')) as db, db:
            db.execute("INSERT INTO frps_client_events VALUES (1,'example',?,'demo','cli',0,1,9000000,0,?,1)",
                       ('a' * 64, '11111111-1111-4111-8111-111111111111'))
        backup = ops.backup(self.runtime, self.backups / 'events.tar.gz')
        target = ops.restore(backup, self.root / 'events-restored')
        with closing(sqlite3.connect(target / 'data/control.sqlite')) as db:
            self.assertEqual(db.execute('PRAGMA user_version').fetchone(), (15,))
            self.assertEqual(db.execute('SELECT client_id,online FROM frps_client_events').fetchall(), [('cli', 1)])

    def test_only_a_complete_pair_of_configurations_is_backed_up(self):
        for name in ('frps.toml', 'frp-plus.toml', 'frpc.toml', 'frp-plus-agent.toml'):
            text = (self.runtime / name).read_text()
            (self.runtime / name).unlink()
            with self.subTest(missing=name), self.assertRaisesRegex(ValueError, 'requires frps.toml'):
                ops.backup(self.runtime, self.backups / 'incomplete.tar.gz')
            local.private(self.runtime / name, text)
        empty = self.root / 'empty'
        empty.mkdir()
        with self.assertRaisesRegex(ValueError, 'requires frps.toml'):
            ops.backup(empty, self.backups / 'empty.tar.gz')

    def test_backup_recovers_committed_wal_and_remaps_private_paths(self):
        database = self.runtime / 'data/control.sqlite'
        connection = sqlite3.connect(database)
        database.chmod(0o600)
        try:
            connection.execute('pragma journal_mode=wal')
            connection.execute('pragma wal_autocheckpoint=0')
            connection.execute('create table samples(value text)')
            connection.execute('insert into samples values (?)', ('18446744073709551616',))
            connection.commit()
            self.assertGreater(Path(str(database) + '-wal').stat().st_size, 0)
            archive = ops.backup(self.runtime, self.backups / 'snapshot.tar.gz')
            connection.execute('insert into samples values (?)', ('later',))
            connection.commit()
            (self.runtime / 'data/server.log').write_text('not backed up')
            destination = self.root / '恢复目录'
            ops.restore(archive, destination)
            restored = sqlite3.connect(destination / 'data/control.sqlite')
            try:
                self.assertEqual(restored.execute('select value from samples').fetchall(), [('18446744073709551616',)])
                self.assertEqual(restored.execute('pragma integrity_check').fetchone(), ('ok',))
            finally:
                restored.close()
            config = tomllib.loads((destination / 'frp-plus.toml').read_text())
            self.assertEqual(config['databaseFile'], str(destination / 'data/control.sqlite'))
            self.assertEqual(config['historyDataPath'], '')
            self.assertEqual((destination / 'frps.toml').read_text(), (self.runtime / 'frps.toml').read_text())
            self.assertFalse((destination / 'data/server.log').exists())
            self.assertEqual(archive.stat().st_mode & 0o777, 0o600)
            for path in destination.rglob('*'):
                self.assertEqual(path.stat().st_mode & 0o777, 0o700 if path.is_dir() else 0o600)
            # A restored installation can itself be backed up.
            ops.backup(destination, self.backups / 'again.tar.gz')
            with self.assertRaises(ValueError):
                ops.restore(archive, destination)
        finally:
            connection.close()

    def test_backup_empty_new_install_and_refuses_existing_output(self):
        path = self.backups / 'initial.tar.gz'
        ops.backup(self.runtime, path)
        ops.restore(path, self.root / 'initial')
        with self.assertRaises(ValueError):
            ops.backup(self.runtime, path)

    def test_installation_shares_the_directory_with_the_programs(self):
        # The way a server is set up: root unpacks the programs, nginx reads
        # install/, and the group of the service reads the configuration.
        programs = self.root / 'programs'
        (programs / 'install').mkdir(parents=True)
        programs.chmod(0o755)
        (programs / 'frp-plus-server').write_text('program')
        archive = ops.backup(self.runtime, self.backups / 'shared.tar.gz')
        self.assertEqual(ops.restore(archive, programs), programs)
        self.assertEqual({path.name for path in programs.iterdir()},
                         {'install', 'frp-plus-server', 'data', 'frps.toml', 'frp-plus.toml', 'frpc.toml', 'frp-plus-agent.toml'})
        self.assertEqual(programs.stat().st_mode & 0o777, 0o755)
        for name in ('frps.toml', 'frp-plus.toml'):
            (programs / name).chmod(0o640)
        ops.backup(programs, self.backups / 'again.tar.gz')
        # One name that is taken stops a restore before it changes anything.
        (programs / 'frps.toml').write_text('kept')
        for name in ('frp-plus.toml', 'frpc.toml', 'frp-plus-agent.toml'):
            (programs / name).unlink()
        (programs / 'data').rename(programs / 'old-data')
        before = {path.name for path in programs.iterdir()}
        with self.assertRaisesRegex(ValueError, 'exists already'):
            ops.restore(archive, programs)
        self.assertEqual({path.name for path in programs.iterdir()}, before)
        self.assertEqual((programs / 'frps.toml').read_text(), 'kept')

    def test_rejects_external_config_reference_and_permissions(self):
        for target, mode in ((self.runtime / 'frps.toml', 0o644), (self.runtime / 'data', 0o750), (self.runtime / 'data/control.sqlite', 0o640)):
            original = target.stat().st_mode & 0o777
            target.chmod(mode)
            with self.subTest(target=target.name), self.assertRaisesRegex(ValueError, 'mode 0600|mode 0700|0600 file'):
                ops.backup(self.runtime, self.backups / 'bad.tar.gz')
            target.chmod(original)
        plus, native = self.runtime / 'frp-plus.toml', self.runtime / 'frps.toml'
        text = plus.read_text()
        plus.write_text(text.replace(str(self.runtime / 'data/control.sqlite'), '/tmp/outside.sqlite'))
        with self.assertRaisesRegex(ValueError, 'inside the data directory'):
            ops.backup(self.runtime, self.backups / 'bad.tar.gz')
        plus.write_text(text)
        # Native settings that point at further files, which the backup would miss.
        text = native.read_text()
        for extra in ('includes = ["/tmp/more.toml"]\n', '[auth.tokenSource]\ntype = "file"\nfile.path = "/tmp/token"\n',
                      '[store]\npath = "/tmp/store.json"\n', '[webServer.tls]\ncertFile = "/tmp/a.crt"\n'):
            native.write_text(extra + text if extra.startswith('includes') else text + extra)
            with self.subTest(extra=extra), self.assertRaisesRegex(ValueError, 'does not cover|inside the data directory'):
                ops.backup(self.runtime, self.backups / 'bad.tar.gz')
        # A path of a URL is no file.
        native.write_text(text)
        client = self.runtime / 'frpc.toml'
        client.write_text(client.read_text() + '[[proxies]]\nname = "web"\ntype = "tcp"\nlocalPort = 80\n[proxies.healthCheck]\ntype = "http"\npath = "/health"\n')
        ops.backup(self.runtime, self.backups / 'health-check.tar.gz')

    def test_backup_rejects_all_nested_runtime_destinations(self):
        child = self.runtime / 'backups'
        child.mkdir(mode=0o700)
        nested = child / 'deeper'
        nested.mkdir(mode=0o700)
        for parent in (self.runtime, child, nested):
            output = parent / 'snapshot.tar.gz'
            with self.subTest(parent=parent), self.assertRaisesRegex(ValueError, 'outside the installation'):
                ops.backup(self.runtime, output)
            self.assertFalse(output.exists())
            self.assertEqual(list(parent.glob('.frp-backup-*')), [])
        # A sibling sharing the runtime's name prefix is still outside it.
        sibling = self.root / (self.runtime.name + '-backups')
        sibling.mkdir(mode=0o700)
        output = sibling / 'snapshot.tar.gz'
        self.assertEqual(ops.backup(self.runtime, output), output)

    def test_restore_rejects_links_traversal_duplicate_and_corrupt_hash(self):
        for kind in ('link', 'traversal', 'duplicate', 'hash'):
            archive = self.backups / (kind + '.tar.gz')
            with tarfile.open(archive, 'w:gz') as out:
                data = b'{}'
                member = tarfile.TarInfo('../escape' if kind == 'traversal' else 'frps.toml')
                member.size = len(data)
                if kind == 'link':
                    member.type, member.linkname = tarfile.SYMTYPE, '/tmp/escape'
                    out.addfile(member)
                else:
                    out.addfile(member, io.BytesIO(data))
                if kind == 'duplicate':
                    out.addfile(member, io.BytesIO(data))
                if kind == 'hash':
                    data = json.dumps({'format': 3, 'original_directory': '/old', 'sha256': {'frps.toml': '0' * 64}}).encode()
                    member = tarfile.TarInfo('BACKUP.json')
                    member.size = len(data)
                    out.addfile(member, io.BytesIO(data))
            archive.chmod(0o600)
            with self.subTest(kind=kind), self.assertRaises((ValueError, FileNotFoundError)):
                ops.restore(archive, self.root / kind)
            self.assertFalse((self.root / kind).exists())
        self.assertFalse((self.root / 'escape').exists())

    def test_unit_generation_confines_writes_and_blocks_injection(self):
        unit = ops.systemd_unit('/opt/frp-plus', '/opt/frp-plus')
        configs = '-c /opt/frp-plus/frps.toml --plus-config /opt/frp-plus/frp-plus.toml'
        for line in ('User=frp-plus', 'UMask=0077', 'ExecStartPre=/opt/frp-plus/frp-plus-server verify ' + configs,
                     'ExecStart=/opt/frp-plus/frp-plus-server ' + configs, 'WorkingDirectory=/opt/frp-plus/data',
                     'ProtectSystem=strict', 'ReadWritePaths=/opt/frp-plus/data'):
            self.assertIn(line + '\n', unit)
        for path in ('/tmp/%n', '/tmp/$HOME', '/tmp/a\nExecStart=/bin/sh', '/tmp/a b', '/tmp/../escape'):
            with self.subTest(path=path), self.assertRaises(ValueError):
                ops.systemd_unit(path, '/opt/frp-plus')

    def test_server_init_writes_two_configurations_and_an_empty_control_store(self):
        # Reuse a generated local certificate to test exact installation bytes.
        certificate_source = self.root / 'tls-source'
        local.initialize(certificate_source, config=local.settings(self.root, {}))
        secret = self.root / 'github-input'
        local.private(secret, 'example-oauth-secret\n')
        config = local.settings(self.root, {'FRP_GITHUB_CLIENT_ID': 'example-id', 'FRP_GITHUB_CLIENT_SECRET_FILE': str(secret),
            'FRP_GITHUB_CALLBACK_URL': 'https://monitor.example.invalid/api/admin/v1/auth/github/callback', 'FRP_GITHUB_ADMIN_IDS': '42'})
        args = argparse.Namespace(directory=str(self.root / 'server🛰'), server_id='primary🛰', bind='127.0.0.1',
            tls_cert=str(certificate_source / 'data/local.crt'), tls_key=str(certificate_source / 'data/local.key'))
        with mock.patch.object(ops, 'settings', return_value=config):
            folder = ops.server_init(args)
        self.assertEqual({path.name for path in folder.iterdir()}, {'frps.toml', 'frp-plus.toml', 'data'})
        self.assertEqual({path.name for path in (folder / 'data').iterdir()}, {'control.sqlite', 'tls.crt', 'tls.key'})
        native = tomllib.loads((folder / 'frps.toml').read_text())
        self.assertEqual(set(native), {'bindAddr', 'bindPort', 'auth'})
        self.assertRegex(native['auth']['token'], '^[0-9a-f]{64}$')
        monitor = tomllib.loads((folder / 'frp-plus.toml').read_text())
        self.assertEqual(monitor['serverID'], 'primary🛰')
        self.assertEqual(monitor['databaseFile'], str(folder / 'data/control.sqlite'))
        self.assertEqual(monitor['certFile'], str(folder / 'data/tls.crt'))
        self.assertEqual(monitor['keyFile'], str(folder / 'data/tls.key'))
        self.assertEqual(monitor['historyDataPath'], '')
        self.assertEqual(monitor['githubAdminIDs'], [42])
        self.assertEqual(monitor['githubClientSecret'], 'example-oauth-secret')
        connection = sqlite3.connect(folder / 'data/control.sqlite')
        self.assertEqual(connection.execute('SELECT count(*) FROM nodes').fetchone(), (0,))
        connection.close()
        archive = ops.backup(folder, self.backups / 'github.tar.gz')
        restored = ops.restore(archive, self.root / 'github-restored🛰')
        restored_config = tomllib.loads((restored / 'frp-plus.toml').read_text())
        self.assertEqual(restored_config['githubClientSecret'], 'example-oauth-secret')
        self.assertEqual(restored_config['certFile'], str(restored / 'data/tls.crt'))

    def test_packaged_tools_leave_a_tidy_installation_directory(self):
        # The layout of the release package: the tools are in share/ and write
        # into the directory above it.
        source = self.root / 'tls-source'
        local.initialize(source, config=local.settings(self.root, {}))
        home = self.root / 'installed'
        for name in frp.SERVER_FILES:
            target = home / 'share' / name
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(SCRIPTS.parent / name, target)
        (home / 'share/.env').write_text('FRP_SERVER_PORT=19737\n')
        shared = {path.relative_to(home) for path in home.rglob('*')}
        environment = {name: value for name, value in os.environ.items() if not name.startswith('FRP_')}
        def tool(*arguments):
            return subprocess.run([sys.executable, str(home / 'share/scripts/ops.py'), *arguments],
                                  capture_output=True, text=True, check=True, cwd='/', env=environment).stdout
        tool('server-init', '--directory', str(home), '--tls-cert', str(source / 'data/local.crt'), '--tls-key', str(source / 'data/local.key'))
        self.assertEqual({path.name for path in home.iterdir()}, {'share', 'frps.toml', 'frp-plus.toml', 'data'})
        self.assertEqual({path.relative_to(home) for path in (home / 'share').rglob('*')} | {Path('share')}, shared)
        self.assertEqual(tomllib.loads((home / 'frps.toml').read_text())['bindPort'], 19737)
        tool('backup', '--directory', str(home), '--output', str(self.backups / 'packaged.tar.gz'))
        self.assertIn('ExecStart=/opt/frp-plus/frp-plus-server ', tool('systemd'))
        self.assertEqual({path.relative_to(home) for path in (home / 'share').rglob('*')} | {Path('share')}, shared)

    def test_restore_preserves_non_path_values_equal_to_an_old_path(self):
        # The demo agent trusts the certificate in the data directory.
        plus = self.runtime / 'frp-plus-agent.toml'
        certificate = self.runtime / 'data/local.crt'
        local.private(certificate, 'certificate')
        plus.write_text(plus.read_text() + 'caFile = ' + json.dumps(str(certificate)) + '\n')
        config = self.runtime / 'frpc.toml'
        before = config.read_text()
        before += '\n[metadatas]\noperator_note = ' + json.dumps(str(certificate)) + '\n'
        config.write_text(before)
        archive = ops.backup(self.runtime, self.backups / 'paths.tar.gz')
        restored = self.root / 'restored-paths'
        ops.restore(archive, restored)
        self.assertEqual((restored / 'frpc.toml').read_text(), before)
        self.assertEqual(tomllib.loads((restored / 'frp-plus-agent.toml').read_text())['caFile'], str(restored / 'data/local.crt'))

    def test_remap_rejects_changes_inside_manual_multiline_string(self):
        text = 'note = """\ncaFile = "/old/data/local.crt"\n"""\n'
        with self.assertRaises(ValueError):
            ops.remap_paths(text, '/old', self.root / 'new')

    def test_database_budget_uses_actual_sqlite_page_size(self):
        source, target = self.runtime / 'large-pages.sqlite', self.backups / 'snapshot.sqlite'
        connection = sqlite3.connect(source)
        source.chmod(0o600)
        try:
            connection.execute('PRAGMA page_size=65536')
            connection.execute('CREATE TABLE value(text TEXT)')
            connection.commit()
            self.assertEqual(connection.execute('PRAGMA page_size').fetchone()[0], 65536)
            with mock.patch.object(ops, 'MAX_FILE', 100000), self.assertRaises(ValueError):
                ops.database_snapshot(source, target)
            self.assertEqual(target.stat().st_size, 0, 'oversized snapshot must fail before allocating its pages')
        finally:
            connection.close()


    def test_backup_excludes_tsdb_but_restores_control_configuration_and_counters(self):
        history = self.runtime / 'data/metrics'
        config = self.runtime / 'frp-plus.toml'
        config.write_text(config.read_text().replace('historyDataPath = ""', 'historyDataPath = ' + json.dumps(str(history))))
        history.mkdir(mode=0o700)
        (history / 'tsdb-sample').write_text('not included')
        db = sqlite3.connect(self.runtime / 'data/control.sqlite')
        with db:
            db.execute("UPDATE nodes SET traffic_period_rx_bytes='9007199254740993',traffic_adjustment_bytes='-3',private_note='private'")
        db.close()
        archive = ops.backup(self.runtime, self.backups / 'control.tar.gz')
        restored = self.root / 'control-restored'
        ops.restore(archive, restored)
        self.assertFalse((restored / 'data/metrics').exists())
        config = tomllib.loads((restored / 'frp-plus.toml').read_text())
        self.assertEqual(config['historyDataPath'], str(restored / 'data/metrics'))
        db = sqlite3.connect(restored / 'data/control.sqlite')
        self.assertEqual(db.execute('SELECT traffic_period_rx_bytes,traffic_adjustment_bytes,private_note FROM nodes').fetchone(), ('9007199254740993', '-3', 'private'))
        db.close()

    def test_restore_rejects_databases_from_other_releases(self):
        for version, application in ((14, 1179798836), (16, 1179798836), (15, 123)):
            with self.subTest(version=version, application=application):
                with closing(sqlite3.connect(self.runtime / 'data/control.sqlite')) as database:
                    database.executescript(f'PRAGMA user_version={version}; PRAGMA application_id={application};')
                archive = ops.backup(self.runtime, self.backups / f'unsupported-{version}-{application}.tar.gz')
                target = self.root / f'unsupported-{version}-{application}'
                with self.assertRaisesRegex(ValueError, 'unsupported control database'):
                    ops.restore(archive, target)
                self.assertFalse(target.exists())

    def test_missing_control_database_is_rejected(self):
        (self.runtime / 'data/control.sqlite').unlink()
        with self.assertRaises(ValueError):
            ops.backup(self.runtime, self.backups / 'missing.tar.gz')

    def test_literal_rejects_whitespace(self):
        for value in ('has space', 'tab\tseparated', 'line\nbreak', ' lead', 'trail '):
            with self.subTest(value=value), self.assertRaises(ValueError):
                ops.literal(value, 'field')
        self.assertEqual(ops.literal('plain-value', 'field'), '"plain-value"')


if __name__ == '__main__':
    unittest.main()
