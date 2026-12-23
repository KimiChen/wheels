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

    def test_restore_keeps_nodes_and_their_events(self):
        with closing(sqlite3.connect(self.runtime / 'data/control.sqlite')) as db, db:
            db.execute("INSERT INTO node_events(node_id,kind,online,occurred_at_ms) VALUES (1,'frp',1,9000000)")
        backup = ops.backup(self.runtime, self.backups / 'events.tar.gz')
        target = ops.restore(backup, self.root / 'events-restored')
        # The demo directory also holds the files of frps and of a node, which
        # belong to other machines and are not part of the backup.
        self.assertEqual({path.name for path in target.iterdir()}, {'frp-plus-overview.toml', 'data'})
        with closing(sqlite3.connect(target / 'data/control.sqlite')) as db:
            self.assertEqual(db.execute('PRAGMA user_version').fetchone(), (16,))
            self.assertEqual(db.execute('SELECT region,kind,online FROM nodes JOIN node_events ON node_id=nodes.id').fetchall(), [('local', 'frp', 1)])

    def test_a_directory_without_configuration_is_not_backed_up(self):
        (self.runtime / 'frp-plus-overview.toml').unlink()
        with self.assertRaisesRegex(ValueError, 'frp-plus-overview.toml is missing'):
            ops.backup(self.runtime, self.backups / 'incomplete.tar.gz')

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
            config = tomllib.loads((destination / 'frp-plus-overview.toml').read_text())
            self.assertEqual(config['databaseFile'], str(destination / 'data/control.sqlite'))
            self.assertEqual(config['historyDataPath'], '')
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
        (programs / 'frp-plus-overview').write_text('program')
        archive = ops.backup(self.runtime, self.backups / 'shared.tar.gz')
        self.assertEqual(ops.restore(archive, programs), programs)
        self.assertEqual({path.name for path in programs.iterdir()}, {'install', 'frp-plus-overview', 'data', 'frp-plus-overview.toml'})
        self.assertEqual(programs.stat().st_mode & 0o777, 0o755)
        (programs / 'frp-plus-overview.toml').chmod(0o640)
        ops.backup(programs, self.backups / 'again.tar.gz')
        # One name that is taken stops a restore before it changes anything.
        (programs / 'frp-plus-overview.toml').write_text('kept')
        (programs / 'data').rename(programs / 'old-data')
        before = {path.name for path in programs.iterdir()}
        with self.assertRaisesRegex(ValueError, 'exists already'):
            ops.restore(archive, programs)
        self.assertEqual({path.name for path in programs.iterdir()}, before)
        self.assertEqual((programs / 'frp-plus-overview.toml').read_text(), 'kept')

    def test_rejects_external_config_reference_and_permissions(self):
        config = self.runtime / 'frp-plus-overview.toml'
        for target, mode in ((config, 0o644), (self.runtime / 'data', 0o750), (self.runtime / 'data/control.sqlite', 0o640)):
            original = target.stat().st_mode & 0o777
            target.chmod(mode)
            with self.subTest(target=target.name), self.assertRaisesRegex(ValueError, 'mode 0600|mode 0700|0600 file'):
                ops.backup(self.runtime, self.backups / 'bad.tar.gz')
            target.chmod(original)
        text = config.read_text()
        for changed in (text.replace(str(self.runtime / 'data/control.sqlite'), '/tmp/outside.sqlite'), 'certFile = "/tmp/a.crt"\n' + text):
            config.write_text(changed)
            with self.assertRaisesRegex(ValueError, 'inside the data directory'):
                ops.backup(self.runtime, self.backups / 'bad.tar.gz')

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
                member = tarfile.TarInfo('../escape' if kind == 'traversal' else 'frp-plus-overview.toml')
                member.size = len(data)
                if kind == 'link':
                    member.type, member.linkname = tarfile.SYMTYPE, '/tmp/escape'
                    out.addfile(member)
                else:
                    out.addfile(member, io.BytesIO(data))
                if kind == 'duplicate':
                    out.addfile(member, io.BytesIO(data))
                if kind == 'hash':
                    data = json.dumps({'format': 4, 'original_directory': '/old', 'sha256': {'frp-plus-overview.toml': '0' * 64}}).encode()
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
        config = '-c /opt/frp-plus/frp-plus-overview.toml'
        for line in ('User=frp-plus', 'UMask=0077', 'ExecStartPre=/opt/frp-plus/frp-plus-overview verify ' + config,
                     'ExecStart=/opt/frp-plus/frp-plus-overview ' + config, 'WorkingDirectory=/opt/frp-plus/data',
                     'ProtectSystem=strict', 'ReadWritePaths=/opt/frp-plus/data'):
            self.assertIn(line + '\n', unit)
        for path in ('/tmp/%n', '/tmp/$HOME', '/tmp/a\nExecStart=/bin/sh', '/tmp/a b', '/tmp/../escape'):
            with self.subTest(path=path), self.assertRaises(ValueError):
                ops.systemd_unit(path, '/opt/frp-plus')

    def regions(self, text=None):
        """A regions file as an operator writes it: private and with comments."""
        path = self.root / f'regions-{len(list(self.root.glob("regions-*")))}.toml'
        local.private(path, text if text is not None else (
            '# hk\n[[regions]]\nid = "hk"\nnumber = 1\nname = "香港"\nserverAddr = "hk.example.invalid"\nserverPort = 9737\ntoken = "a \\"quoted\\" token"\n'
            '[[regions]]\nid = "tyo"\nnumber = 2\nname = "东京"\nserverAddr = "192.0.2.2"\nserverPort = 9738\ntoken = "other"\n'))
        return str(path)

    def init(self, name, config=None, **options):
        args = argparse.Namespace(**{'directory': str(self.root / name), 'bind': '127.0.0.1', 'tls_cert': None, 'tls_key': None, 'regions': None, **options})
        args.regions = args.regions or self.regions()
        with mock.patch.object(ops, 'settings', return_value=config or local.settings(self.root, {})):
            return ops.overview_init(args)

    def test_init_writes_the_configuration_and_an_empty_control_store(self):
        secret = self.root / 'github-input'
        local.private(secret, 'example-oauth-secret\n')
        config = local.settings(self.root, {'FRP_GITHUB_CLIENT_ID': 'example-id', 'FRP_GITHUB_CLIENT_SECRET_FILE': str(secret),
            'FRP_GITHUB_CALLBACK_URL': 'https://monitor.example.invalid/api/admin/v1/auth/github/callback', 'FRP_GITHUB_ADMIN_IDS': '42'})
        folder = self.init('server🛰', config)
        self.assertEqual({path.name for path in folder.iterdir()}, {'frp-plus-overview.toml', 'data'})
        self.assertEqual({path.name for path in (folder / 'data').iterdir()}, {'control.sqlite'})
        monitor = tomllib.loads((folder / 'frp-plus-overview.toml').read_text())
        self.assertEqual((monitor['bindAddr'], monitor['bindPort'], monitor['reportIntervalSeconds']), ('127.0.0.1', 7402, 5))
        self.assertEqual(monitor['databaseFile'], str(folder / 'data/control.sqlite'))
        self.assertNotIn('certFile', monitor)
        self.assertEqual(monitor['historyDataPath'], '')
        self.assertEqual((monitor['githubAdminIDs'], monitor['githubClientSecret']), ([42], 'example-oauth-secret'))
        self.assertEqual([region['id'] for region in monitor['regions']], ['hk', 'tyo'])
        self.assertEqual(monitor['regions'][0], {'id': 'hk', 'number': 1, 'name': '香港', 'serverAddr': 'hk.example.invalid', 'serverPort': 9737, 'token': 'a "quoted" token'})
        with closing(sqlite3.connect(folder / 'data/control.sqlite')) as connection:
            self.assertEqual(connection.execute('SELECT count(*) FROM nodes').fetchone(), (0,))
        archive = ops.backup(folder, self.backups / 'github.tar.gz')
        restored = ops.restore(archive, self.root / 'github-restored🛰')
        again = tomllib.loads((restored / 'frp-plus-overview.toml').read_text())
        self.assertEqual(again['databaseFile'], str(restored / 'data/control.sqlite'))
        self.assertEqual({**again, 'databaseFile': ''}, {**monitor, 'databaseFile': ''})

    def test_init_with_a_certificate_of_its_own(self):
        source = self.root / 'tls-source'
        local.initialize(source, config=local.settings(self.root, {}))
        certificate, key = str(source / 'data/local.crt'), str(source / 'data/local.key')
        folder = self.init('direct', bind='0.0.0.0', tls_cert=certificate, tls_key=key)
        monitor = tomllib.loads((folder / 'frp-plus-overview.toml').read_text())
        self.assertEqual((monitor['certFile'], monitor['keyFile']), (str(folder / 'data/tls.crt'), str(folder / 'data/tls.key')))
        restored = ops.restore(ops.backup(folder, self.backups / 'direct.tar.gz'), self.root / 'direct-restored')
        self.assertEqual(tomllib.loads((restored / 'frp-plus-overview.toml').read_text())['certFile'], str(restored / 'data/tls.crt'))
        with self.assertRaisesRegex(ValueError, 'belong together'):
            self.init('half', tls_cert=certificate)

    def test_init_refuses_a_public_or_misshapen_regions_file(self):
        public = Path(self.regions())
        public.chmod(0o644)
        for path in (str(public), self.regions('token = "x"\n'), self.regions('[[regions]]\nid = "hk"\n'),
                     self.regions(Path(self.regions()).read_text() + 'extra = 1\n'),
                     self.regions(Path(self.regions()).read_text().replace('9737', '"9737"'))):
            with self.subTest(path=path), self.assertRaises(ValueError):
                self.init('refused', regions=path)
            self.assertFalse((self.root / 'refused').exists())

    def test_packaged_tools_leave_a_tidy_installation_directory(self):
        # The layout of the release package: the tools are in share/ and write
        # into the directory above it.
        home = self.root / 'installed'
        for name in frp.OVERVIEW_FILES:
            target = home / 'share' / name
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(SCRIPTS.parent / name, target)
        (home / 'share/.env').write_text('FRP_MONITOR_PORT=17402\n')
        shared = {path.relative_to(home) for path in home.rglob('*')}
        environment = {name: value for name, value in os.environ.items() if not name.startswith('FRP_')}
        def tool(*arguments):
            return subprocess.run([sys.executable, str(home / 'share/scripts/ops.py'), *arguments],
                                  capture_output=True, text=True, check=True, cwd='/', env=environment).stdout
        # The packaged example is a valid regions file once its values are filled in.
        example = self.regions((SCRIPTS.parent / 'packaging/regions.example.toml').read_text(encoding='utf-8'))
        tool('init', '--directory', str(home), '--regions', example)
        self.assertEqual({path.name for path in home.iterdir()}, {'share', 'frp-plus-overview.toml', 'data'})
        self.assertEqual({path.relative_to(home) for path in (home / 'share').rglob('*')} | {Path('share')}, shared)
        config = tomllib.loads((home / 'frp-plus-overview.toml').read_text())
        self.assertEqual((config['bindPort'], len(config['regions'])), (17402, 6))
        tool('backup', '--directory', str(home), '--output', str(self.backups / 'packaged.tar.gz'))
        self.assertIn('ExecStart=/opt/frp-plus/frp-plus-overview ', tool('systemd'))
        self.assertEqual({path.relative_to(home) for path in (home / 'share').rglob('*')} | {Path('share')}, shared)

    def test_restore_preserves_non_path_values_equal_to_an_old_path(self):
        config = self.runtime / 'frp-plus-overview.toml'
        database = str(self.runtime / 'data/control.sqlite')
        config.write_text(config.read_text().replace('name = "本机"', 'name = ' + json.dumps(database)))
        restored = ops.restore(ops.backup(self.runtime, self.backups / 'paths.tar.gz'), self.root / 'restored-paths')
        after = tomllib.loads((restored / 'frp-plus-overview.toml').read_text())
        self.assertEqual(after['regions'][0]['name'], database)
        self.assertEqual(after['databaseFile'], str(restored / 'data/control.sqlite'))

    def test_remap_rejects_changes_inside_manual_multiline_string(self):
        text = 'note = """\ncertFile = "/old/data/tls.crt"\n"""\n'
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
        config = self.runtime / 'frp-plus-overview.toml'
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
        config = tomllib.loads((restored / 'frp-plus-overview.toml').read_text())
        self.assertEqual(config['historyDataPath'], str(restored / 'data/metrics'))
        db = sqlite3.connect(restored / 'data/control.sqlite')
        self.assertEqual(db.execute('SELECT traffic_period_rx_bytes,traffic_adjustment_bytes,private_note FROM nodes').fetchone(), ('9007199254740993', '-3', 'private'))
        db.close()

    def test_restore_rejects_databases_from_other_releases(self):
        for version, application in ((15, 1179798836), (17, 1179798836), (16, 123)):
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


if __name__ == '__main__':
    unittest.main()
