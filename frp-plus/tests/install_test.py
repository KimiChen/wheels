"""Run the node install script against a stand-in monitor.

The script needs root, and systemd or launchd. Here the commands that touch the
system (id, uname, useradd, chown, systemctl, launchctl, sudo) are replaced by
recorders on PATH and FRP_PLUS_ROOT points the script at a temporary directory,
so every other step runs for real: the downloads over verified TLS, the
checksum, the registration request and the files it writes. The stand-ins also
decide which system the script sees, so both halves run on either.
"""
import hashlib
import http.server
import os
import plistlib
from pathlib import Path
import shutil
import ssl
import subprocess
import tempfile
import threading
import time
import tomllib
import unittest


ROOT = Path(__file__).resolve().parents[1]
SCRIPT = ROOT / 'packaging/install-agent.sh'
TOOLS = [shutil.which(name) for name in ('sh', 'curl', 'openssl', 'sha256sum')]
# The native agent built by `frp.py build --native`. With it the test also
# checks that the real program accepts the configuration the script writes.
AGENT = os.environ.get('FRP_TUNNEL_E2E_AGENT')
KEY = 'k' * 43
RELAY_KEY = 'r' * 43
TOKEN = 't' * 43
# Characters that mean something to TOML, sed or the shell.
FRP_TOKEN = 'frp "secret"=with\\signs/&$HOME`'
BINARY = 'frp-plus-agent-linux-amd64'
STUBS = {
    'id': '[ "$1" = -u ] && echo "${STUB_UID:-0}" && exit 0\nexit 1\n',
    'uname': 'case "$1" in -s) echo Linux ;; -m) echo x86_64 ;; -n) echo edge-01 ;; esac\n',
    'useradd': 'echo "useradd $*" >>"$STUB_LOG"\n',
    'chown': 'echo "chown $*" >>"$STUB_LOG"\n',
    'systemctl': 'echo "systemctl $*" >>"$STUB_LOG"\n',
    'sudo': 'echo "sudo $*" >>"$STUB_LOG"\nSTUB_UID=0 SUDO_USER=alex exec "$@"\n',
}
MAC_BINARY = 'frp-plus-agent-darwin-arm64'
MAC_STUBS = {
    # A terminal under Rosetta names the wrong processor.
    'uname': 'case "$1" in -s) echo Darwin ;; -m) echo x86_64 ;; -n) echo mac-01.local ;; esac\n',
    'sysctl': '[ "$*" = "-n hw.optional.arm64" ] && [ -z "${STUB_INTEL:-}" ] && echo 1\n',
    'sw_vers': 'echo "${STUB_MACOS:-15.6}"\n',
    # Like launchd, the stand-in still knows a stopped service for a moment.
    'launchctl': """echo "launchctl $*" >>"$STUB_LOG"
case "$1" in
    bootstrap) [ ! -e "$STUB_LOG.loaded" ] && touch "$STUB_LOG.loaded" ;;
    bootout) [ -e "$STUB_LOG.loaded" ] && touch "$STUB_LOG.stopping" ;;
    print) [ -e "$STUB_LOG.loaded" ] && if [ -e "$STUB_LOG.stopping" ]; then rm "$STUB_LOG.stopping" "$STUB_LOG.loaded"; fi ;;
esac
""",
}


class Monitor(http.server.BaseHTTPRequestHandler):
    protocol_version = 'HTTP/1.1'

    def log_message(self, *_args):
        pass

    def reply(self, status, body):
        self.send_response(status)
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        self.server.downloads.append(self.path)
        body = self.server.files.get(self.path)
        self.reply(404 if body is None else 200, body or b'')

    def do_POST(self):
        form = self.rfile.read(int(self.headers['Content-Length'])).decode()
        self.server.registrations.append((self.path, self.headers.get('Authorization'), form))
        if self.headers.get('Authorization') == 'Bearer ' + RELAY_KEY:
            self.reply(201, f'id=8\ntoken={TOKEN}\n'.encode())
            return
        if self.headers.get('Authorization') != 'Bearer ' + KEY:
            self.reply(401, b'')
            return
        self.reply(201, f'id=7\ntoken={TOKEN}\nclient_id=node-7\nfrp_addr=hk.example.invalid\nfrp_port=9737\nfrp_token={FRP_TOKEN}\n'.encode())


class InstallCase(unittest.TestCase):
    binary, stubs, unit_path = BINARY, STUBS, 'etc/systemd/system/frp-plus-agent.service'

    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory(prefix='frp-plus-install-')
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name).resolve()
        self.target = self.root / 'target'
        self.home = self.target / 'opt/frp-plus-agent'
        self.program = self.home / 'frp-plus-agent'
        self.unit = self.target / self.unit_path
        self.log = self.root / 'commands.log'
        self.log.write_text('')
        stubs = self.root / 'stubs'
        stubs.mkdir()
        for name, body in self.stubs.items():
            (stubs / name).write_text('#!/bin/sh\n' + body)
            (stubs / name).chmod(0o755)
        self.certificate, key = self.root / 'certificate.pem', self.root / 'key.pem'
        subprocess.run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1', '-subj', '/CN=localhost',
                        '-addext', 'subjectAltName=DNS:localhost', '-out', str(self.certificate), '-keyout', str(key)],
                       check=True, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, timeout=15)
        self.monitor = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Monitor)
        tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        tls.load_cert_chain(self.certificate, key)
        self.monitor.socket = tls.wrap_socket(self.monitor.socket, server_side=True)
        self.agent = Path(AGENT).read_bytes() if AGENT else b'#!/bin/sh\nexit 0\n'
        self.monitor.files = {
            '/install/' + self.binary: self.agent,
            '/install/agent.sh': SCRIPT.read_bytes(),
            '/install/SHA256SUMS': f'{hashlib.sha256(self.agent).hexdigest()}  {self.binary}\n'.encode(),
        }
        self.monitor.downloads, self.monitor.registrations = [], []
        thread = threading.Thread(target=self.monitor.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(thread.join, 5)
        self.addCleanup(self.monitor.server_close)
        self.addCleanup(self.monitor.shutdown)
        self.address = f'https://localhost:{self.monitor.server_port}'
        self.environment = {
            'PATH': f'{stubs}{os.pathsep}{os.environ["PATH"]}', 'TMPDIR': str(self.root), 'STUB_LOG': str(self.log),
            'FRP_PLUS_ROOT': str(self.target), 'CURL_CA_BUNDLE': str(self.certificate),
        }

    def script(self, *arguments, **environment):
        return subprocess.run(['sh', str(SCRIPT), *arguments], env={**self.environment, **environment},
                              capture_output=True, text=True, timeout=60)

    def commands(self):
        return self.log.read_text().splitlines()


@unittest.skipUnless(all(TOOLS), 'sh, curl, openssl and sha256sum are required to run the install script')
class InstallTests(InstallCase):
    def test_install_registers_the_machine_and_starts_its_service(self):
        installed = self.script(self.address, KEY)
        self.assertEqual(installed.returncode, 0, installed.stderr)
        self.assertIn('node 7', installed.stdout)
        self.assertEqual(self.monitor.registrations, [('/agent/v1/enroll', 'Bearer ' + KEY, 'name=edge-01')])

        self.assertEqual({path.name for path in self.home.iterdir()}, {'frp-plus-agent', 'frpc.toml', 'frp-plus-agent.toml'})
        self.assertEqual(self.home.stat().st_mode & 0o777, 0o755)
        native, plus = self.home / 'frpc.toml', self.home / 'frp-plus-agent.toml'
        for path in (native, plus):
            self.assertEqual(path.stat().st_mode & 0o777, 0o600)
        self.assertEqual(tomllib.loads(native.read_text()), {
            'serverAddr': 'hk.example.invalid', 'serverPort': 9737, 'user': 'node-7', 'clientID': 'node-7', 'loginFailExit': False,
            'auth': {'method': 'token', 'token': FRP_TOKEN},
        })
        self.assertEqual(tomllib.loads(plus.read_text()), {
            'endpoint': f'wss://localhost:{self.monitor.server_port}/agent/v1/ws', 'token': TOKEN,
        })
        self.assertEqual(self.program.read_bytes(), self.agent)
        self.assertEqual(self.program.stat().st_mode & 0o777, 0o755)
        if AGENT:
            checked = subprocess.run([str(self.program), 'verify', '-c', str(native), '--plus-config', str(plus)],
                                     capture_output=True, text=True, timeout=30)
            self.assertEqual(checked.returncode, 0, checked.stdout + checked.stderr)
            self.assertEqual(checked.stdout.count('syntax is ok'), 2)
        unit = self.unit.read_text()
        self.assertEqual(self.unit.stat().st_mode & 0o777, 0o644)
        for line in ('User=frp-plus-agent', 'UMask=0077', f'ExecStartPre={self.program} verify -c {native} --plus-config {plus}',
                     f'ExecStart={self.program} -c {native} --plus-config {plus}', 'WantedBy=multi-user.target'):
            self.assertIn(line + '\n', unit)
        # Mount, network or filesystem isolation would change what the agent measures on the host.
        for option in ('PrivateNetwork=', 'PrivateMounts=', 'PrivateTmp=', 'ProtectProc=', 'ProtectSystem=', 'ProtectHome='):
            self.assertNotIn(option, unit)
        self.assertEqual(self.commands(), [
            'useradd --system --user-group --no-create-home --shell /usr/sbin/nologin frp-plus-agent',
            # Only the configuration changes hands. The directory and the program stay
            # with root, so the service cannot replace the program it runs as.
            f'chown frp-plus-agent:frp-plus-agent {plus} {native}',
            'systemctl daemon-reload',
            'systemctl enable --now frp-plus-agent.service',
        ])

        # A second run would register the same machine as another node.
        again = self.script(self.address, KEY)
        self.assertNotEqual(again.returncode, 0)
        self.assertIn('already installed', again.stderr)
        self.assertEqual(len(self.monitor.registrations), 1)

        removed = self.script('uninstall')
        self.assertEqual(removed.returncode, 0, removed.stderr)
        for path in (self.unit, self.home):
            self.assertFalse(path.exists())
        self.assertEqual(self.commands()[-2:], ['systemctl disable --now frp-plus-agent.service', 'systemctl daemon-reload'])

    def test_a_relay_is_installed_without_an_frpc(self):
        installed = self.script(self.address, RELAY_KEY)
        self.assertEqual(installed.returncode, 0, installed.stderr)
        self.assertIn('relay 8', installed.stdout)
        self.assertEqual({path.name for path in self.home.iterdir()}, {'frp-plus-agent', 'frp-plus-agent.toml', 'state'})
        plus, state = self.home / 'frp-plus-agent.toml', self.home / 'state'
        self.assertEqual((plus.stat().st_mode & 0o777, state.stat().st_mode & 0o777), (0o600, 0o700))
        self.assertEqual(tomllib.loads(plus.read_text()), {
            'endpoint': f'wss://localhost:{self.monitor.server_port}/agent/v1/ws', 'token': TOKEN,
            'forwarding': {'file': str(state / 'forwards.json')},
        })
        unit = self.unit.read_text()
        for line in (f'ExecStartPre={self.program} verify --plus-config {plus}', f'ExecStart={self.program} relay --plus-config {plus}'):
            self.assertIn(line + '\n', unit)
        for path in (state, plus):
            self.assertIn(f'chown frp-plus-agent:frp-plus-agent {path}', self.commands())
        if AGENT:
            checked = subprocess.run([str(self.program), 'verify', '--plus-config', str(plus)], capture_output=True, text=True, timeout=30)
            self.assertEqual((checked.returncode, checked.stdout.count('syntax is ok')), (0, 1), checked.stdout + checked.stderr)
        self.assertEqual(self.script('uninstall').returncode, 0)
        self.assertFalse(self.home.exists() or self.unit.exists())

    def test_a_user_without_root_installs_through_sudo(self):
        # Root runs the command as it is; the script turns to sudo for anyone else.
        installed = self.script(self.address, KEY, STUB_UID='1000')
        self.assertEqual(installed.returncode, 0, installed.stderr)
        self.assertIn('node 7', installed.stdout)
        self.assertEqual(self.commands()[0], f'sudo sh -s -- {self.address} {KEY}')
        self.assertEqual(self.commands()[-1], 'systemctl enable --now frp-plus-agent.service')
        self.assertEqual(self.monitor.downloads[0], '/install/agent.sh')
        self.assertEqual(len(self.monitor.registrations), 1)
        self.assertTrue(self.unit.exists())
        # A failure behind sudo is a failure of the command.
        self.assertNotEqual(self.script(self.address, KEY, STUB_UID='1000').returncode, 0)

    def test_a_user_who_cannot_become_root_is_told_so(self):
        bare = self.root / 'bare'
        bare.mkdir()
        for name in ('id', 'uname'):
            (bare / name).symlink_to(self.root / 'stubs' / name)
        for tool in TOOLS[:2]:
            (bare / Path(tool).name).symlink_to(tool)
        missing = subprocess.run([TOOLS[0], str(SCRIPT), self.address, KEY], capture_output=True, text=True, timeout=60,
                                 env={**self.environment, 'PATH': str(bare), 'STUB_UID': '1000'})
        self.assertNotEqual(missing.returncode, 0)
        self.assertIn('run this as root', missing.stderr)
        # Without the script to hand over, sudo is never started.
        del self.monitor.files['/install/agent.sh']
        offline = self.script(self.address, KEY, STUB_UID='1000')
        self.assertNotEqual(offline.returncode, 0)
        self.assertIn('install script', offline.stderr)
        self.assertEqual(self.commands(), [])
        self.assertEqual(self.monitor.registrations, [])

    def test_a_run_that_cannot_finish_leaves_no_node_and_no_service(self):
        # Refused before anything is fetched.
        for arguments, environment in (
            (('uninstall',), {'STUB_UID': '1000'}),
            ((self.address.replace('https://', 'http://'), KEY), {}),
            ((self.address + '/admin', KEY), {}),
            ((self.address,), {}),
        ):
            with self.subTest(arguments=arguments, environment=environment):
                self.assertNotEqual(self.script(*arguments, **environment).returncode, 0)
                self.assertEqual(self.monitor.downloads, [])
        # A damaged program stops the run before the machine is registered.
        good = self.monitor.files['/install/SHA256SUMS']
        self.monitor.files['/install/SHA256SUMS'] = f'{"0" * 64}  {BINARY}\n'.encode()
        damaged = self.script(self.address, KEY)
        self.assertNotEqual(damaged.returncode, 0)
        self.assertIn('damaged', damaged.stderr)
        self.assertEqual(self.monitor.registrations, [])
        self.assertFalse(self.home.exists())
        # A wrong installation key is refused by the monitor: nothing private is
        # written and no service is set up, so the command can simply be run again.
        self.monitor.files['/install/SHA256SUMS'] = good
        refused = self.script(self.address, 'w' * 43)
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn('401', refused.stderr)
        self.assertEqual(len(self.monitor.registrations), 1)
        self.assertEqual([path.name for path in self.home.iterdir()], ['frp-plus-agent'])
        self.assertFalse(self.unit.exists())
        self.assertNotIn('systemctl', self.log.read_text())
        self.assertEqual(self.script(self.address, KEY).returncode, 0)


@unittest.skipUnless(all(TOOLS[:3]) and shutil.which('shasum'), 'sh, curl, openssl and shasum are required to run the install script')
class MacInstallTests(InstallCase):
    binary, stubs, unit_path = MAC_BINARY, {**STUBS, **MAC_STUBS}, 'Library/LaunchDaemons/frp-plus-agent.plist'

    def install(self, key=KEY, **environment):
        """Run the command as people do, without root."""
        return self.script(self.address, key, STUB_UID='501', **environment)

    def test_install_uninstall_and_reinstall(self):
        installed = self.install()
        self.assertEqual(installed.returncode, 0, installed.stderr)
        self.assertIn('node 7', installed.stdout)
        self.assertIn('launchctl print', installed.stdout)
        self.assertEqual(self.monitor.registrations, [('/agent/v1/enroll', 'Bearer ' + KEY, 'name=mac-01.local')])
        self.assertIn('/install/' + MAC_BINARY, self.monitor.downloads)

        logs = self.home / 'logs'
        self.assertEqual({path.name for path in self.home.iterdir()}, {'frp-plus-agent', 'frpc.toml', 'frp-plus-agent.toml', 'logs'})
        native, plus = self.home / 'frpc.toml', self.home / 'frp-plus-agent.toml'
        for path, mode in ((self.home, 0o755), (self.program, 0o755), (native, 0o600), (plus, 0o600), (logs, 0o700), (self.unit, 0o644)):
            self.assertEqual(path.stat().st_mode & 0o777, mode, path)
        self.assertEqual(self.program.read_bytes(), self.agent)
        self.assertEqual(tomllib.loads(native.read_text()), {
            'serverAddr': 'hk.example.invalid', 'serverPort': 9737, 'user': 'node-7', 'clientID': 'node-7', 'loginFailExit': False,
            'auth': {'method': 'token', 'token': FRP_TOKEN},
            'log': {'to': str(logs / 'frp-plus-agent.log'), 'maxDays': 7},
        })
        self.assertEqual(tomllib.loads(plus.read_text()), {
            'endpoint': f'wss://localhost:{self.monitor.server_port}/agent/v1/ws', 'token': TOKEN,
        })
        service = plistlib.loads(self.unit.read_bytes())
        self.assertEqual(service, {
            'Label': 'frp-plus-agent', 'UserName': 'alex', 'Umask': '077', 'WorkingDirectory': str(self.home),
            'ProgramArguments': [str(self.program), '-c', str(native), '--plus-config', str(plus)],
            'RunAtLoad': True, 'KeepAlive': {'SuccessfulExit': False}, 'ExitTimeOut': 10, 'ProcessType': 'Interactive',
            'SoftResourceLimits': {'NumberOfFiles': 65536},
            'StandardOutPath': str(logs / 'launchd.log'), 'StandardErrorPath': str(logs / 'launchd.log'),
        })
        self.assertEqual(self.commands(), [
            f'sudo sh -s -- {self.address} {KEY}',
            # The person who installs runs the service. The directory and the program stay with root.
            f'chown alex {plus} {native}',
            f'chown alex {logs}',
            'launchctl enable system/frp-plus-agent',
            f'launchctl bootstrap system {self.unit}',
        ])
        if AGENT:
            self.check_service(service, logs)

        again = self.install()
        self.assertNotEqual(again.returncode, 0)
        self.assertIn('already installed', again.stderr)
        self.assertEqual(len(self.monitor.registrations), 1)

        # A reinstall may follow at once, so the removal waits until launchd has let go of the service.
        before = len(self.commands())
        removed = self.script('uninstall')
        self.assertEqual(removed.returncode, 0, removed.stderr)
        self.assertFalse(self.unit.exists() or self.home.exists())
        self.assertEqual(self.commands()[before:], ['launchctl bootout system/frp-plus-agent', *['launchctl print system/frp-plus-agent'] * 2])
        back = self.install()
        self.assertEqual(back.returncode, 0, back.stderr)
        self.assertTrue(self.unit.exists() and native.exists())
        # Removing what is not there is no failure.
        self.assertEqual([self.script('uninstall').returncode for _ in range(2)], [0, 0])

    def test_a_relay_logs_to_the_file_of_launchd(self):
        installed = self.install(RELAY_KEY)
        self.assertEqual(installed.returncode, 0, installed.stderr)
        plus, logs = self.home / 'frp-plus-agent.toml', self.home / 'logs'
        self.assertEqual({path.name for path in self.home.iterdir()}, {'frp-plus-agent', 'frp-plus-agent.toml', 'logs', 'state'})
        service = plistlib.loads(self.unit.read_bytes())
        self.assertEqual(service['ProgramArguments'], [str(self.program), 'relay', '--plus-config', str(plus)])
        self.assertEqual(service['StandardOutPath'], str(logs / 'launchd.log'))

    def check_service(self, service, logs):
        """The real program accepts the files, logs where they say and leaves within the time launchd gives it."""
        checked = subprocess.run([service['ProgramArguments'][0], 'verify', *service['ProgramArguments'][1:]],
                                 capture_output=True, text=True, timeout=30)
        self.assertEqual(checked.returncode, 0, checked.stdout + checked.stderr)
        self.assertEqual(checked.stdout.count('syntax is ok'), 2)
        with subprocess.Popen(service['ProgramArguments'], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL) as agent:
            deadline = time.monotonic() + 15
            while not (logs / 'frp-plus-agent.log').exists() and time.monotonic() < deadline:
                time.sleep(0.05)
            agent.terminate()
            agent.wait(service['ExitTimeOut'])
        self.assertTrue((logs / 'frp-plus-agent.log').read_text())

    def test_a_mac_that_cannot_run_the_agent_is_refused_before_it_is_registered(self):
        for environment, message in (
            ({'STUB_INTEL': '1'}, 'Apple silicon'),
            ({'STUB_MACOS': '14.7.1'}, 'macOS 15 or later'),
            # Without sudo there is no user to run the service as.
            ({'STUB_UID': '0'}, 'as the user'),
        ):
            with self.subTest(environment=environment):
                refused = self.script(self.address, KEY, **{'STUB_UID': '501', **environment})
                self.assertNotEqual(refused.returncode, 0)
                self.assertIn(message, refused.stderr)
        self.assertNotIn('/install/' + MAC_BINARY, self.monitor.downloads)
        self.monitor.files['/install/SHA256SUMS'] = f'{"0" * 64}  {MAC_BINARY}\n'.encode()
        damaged = self.install()
        self.assertNotEqual(damaged.returncode, 0)
        self.assertIn('damaged', damaged.stderr)
        self.assertEqual(self.monitor.registrations, [])
        self.assertFalse(self.home.exists() or self.unit.exists())
        self.assertNotIn('launchctl', self.log.read_text())

    def test_a_refused_registration_leaves_no_service(self):
        refused = self.install('w' * 43)
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn('401', refused.stderr)
        self.assertEqual([path.name for path in self.home.iterdir()], ['frp-plus-agent'])
        self.assertFalse(self.unit.exists())
        self.assertNotIn('launchctl', self.log.read_text())
        self.assertEqual(self.install().returncode, 0)


if __name__ == '__main__':
    unittest.main()
