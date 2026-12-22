"""Exercise the shipped nginx fragment against an isolated HTTPS proxy."""
import base64
import hashlib
import http.client
import http.server
from pathlib import Path
import shutil
import socket
import ssl
import subprocess
import tempfile
import threading
import time
import unittest
import zlib


ROOT = Path(__file__).resolve().parents[1]
NGINX = shutil.which('nginx') or ('/opt/homebrew/bin/nginx' if Path('/opt/homebrew/bin/nginx').is_file() else None)
OPENSSL = shutil.which('openssl')
# Stands in for a snapshot: JSON, and long enough for nginx to compress.
SNAPSHOT = b'{"nodes":[' + b','.join([b'{"name":"fixture"}'] * 40) + b']}'


class Backend(http.server.BaseHTTPRequestHandler):
    protocol_version = 'HTTP/1.1'

    def log_message(self, *_args):
        pass

    def do_GET(self):
        if self.path.startswith('/events/'):
            self.send_response(200)
            self.send_header('Content-Type', 'text/event-stream')
            self.send_header('Cache-Control', 'no-cache')
            self.end_headers()
            try:
                self.wfile.write(b': ready\n\n')
                self.wfile.flush()
                while not self.server.stopping.wait(0.1):
                    self.wfile.write(b': keepalive\n\n')
                    self.wfile.flush()
            except (BrokenPipeError, ConnectionResetError):
                pass
            self.close_connection = True
            return
        if self.path == '/agent/v1/ws':
            if self.headers.get('Upgrade', '').lower() != 'websocket':
                self.send_error(400)
                return
            key = self.headers['Sec-WebSocket-Key']
            accept = base64.b64encode(hashlib.sha1((key + '258EAFA5-E914-47DA-95CA-C5AB0DC85B11').encode()).digest()).decode()
            self.send_response(101)
            self.send_header('Upgrade', 'websocket')
            self.send_header('Connection', 'Upgrade')
            self.send_header('Sec-WebSocket-Accept', accept)
            self.send_header('X-Observed-Host', self.headers.get('Host', ''))
            self.end_headers()
            self.close_connection = True
            return
        body, kind = b'proxied\n', 'text/plain'
        if self.path.endswith('/v1/nodes'):
            body, kind = SNAPSHOT, 'application/json; charset=utf-8'
        self.send_response(200)
        self.send_header('Content-Type', kind)
        self.send_header('X-Has-Credentials', str(bool(self.headers.get('Cookie') or self.headers.get('Authorization'))))
        self.send_header('Content-Length', str(len(body)))
        self.send_header('X-Observed-Host', self.headers.get('Host', ''))
        self.end_headers()
        self.wfile.write(body)


@unittest.skipUnless(NGINX and OPENSSL, 'nginx and openssl are required for the isolated proxy test')
class NginxTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory(prefix='frp-plus-nginx-')
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name).resolve()
        self.backend = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Backend)
        self.backend.stopping = threading.Event()
        self.backend_thread = threading.Thread(target=self.backend.serve_forever, daemon=True)
        self.backend_thread.start()
        self.addCleanup(self.close_backend)
        with socket.socket() as listener:
            listener.bind(('127.0.0.1', 0))
            self.port = listener.getsockname()[1]
        self.authority = f'monitor.example.invalid:{self.port}'
        certificate, key = self.root / 'certificate.pem', self.root / 'key.pem'
        subprocess.run([OPENSSL, 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1',
                        '-subj', '/CN=monitor.example.invalid', '-out', str(certificate), '-keyout', str(key)],
                       check=True, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, timeout=15)
        fragment = (ROOT / 'packaging/nginx.conf.example').read_text(encoding='utf-8')
        fragment = fragment.replace('listen 443 ssl;', f'listen 127.0.0.1:{self.port} ssl;')
        fragment = fragment.replace('/etc/nginx/tls/monitor.example.invalid/fullchain.pem', str(certificate))
        fragment = fragment.replace('/etc/nginx/tls/monitor.example.invalid/privkey.pem', str(key))
        fragment = fragment.replace('127.0.0.1:17401', f'127.0.0.1:{self.backend.server_port}')
        install = self.root / 'package/install'
        install.mkdir(parents=True)
        (install / 'agent.sh').write_text('install script fixture\n', encoding='utf-8')
        (self.root / 'package/server.toml').write_text('outside the served directory\n', encoding='utf-8')
        fragment = fragment.replace('alias /opt/frp-plus/install/;', f'alias "{install}/";')
        # Exercise all sample virtual hosts in one isolated listener.
        for suffix, domain, port in [('overview', 'status', 7402), ('vhost', 'hk', 18081)]:
            extra = (ROOT / f'packaging/nginx-{suffix}.conf.example').read_text(encoding='utf-8')
            extra = extra.replace('listen 443 ssl;', f'listen 127.0.0.1:{self.port} ssl;')
            extra = extra.replace(f'/etc/nginx/tls/{domain}.example.invalid/fullchain.pem', str(certificate))
            extra = extra.replace(f'/etc/nginx/tls/{domain}.example.invalid/privkey.pem', str(key))
            extra = extra.replace(f'127.0.0.1:{port}', f'127.0.0.1:{self.backend.server_port}')
            if self._testMethodName == 'test_overview_allowed_gateway':
                extra = extra.replace('allow 192.0.2.0/24;', 'allow 127.0.0.1;')
            fragment += '\n' + extra
        if self._testMethodName == 'test_only_overview_reads_public_feeds':
            fragment = fragment.replace('# allow 192.0.2.10;', 'allow 192.0.2.10;').replace('# deny all;', 'deny all;')
        (self.root / 'monitor.conf').write_text(fragment, encoding='utf-8')
        self.config = self.root / 'nginx.conf'
        # "gzip on" in the http block is what the nginx.conf of Debian and
        # Ubuntu ships with. The fragments are tested under it, so that a
        # fragment relying on compression being off by default fails here.
        self.config.write_text(f'''worker_processes 1;
pid "{self.root / 'nginx.pid'}";
error_log "{self.root / 'error.log'}";
events {{ worker_connections 256; }}
http {{
    gzip on;
    access_log off;
    client_body_temp_path "{self.root / 'client_body'}";
    proxy_temp_path "{self.root / 'proxy'}";
    fastcgi_temp_path "{self.root / 'fastcgi'}";
    uwsgi_temp_path "{self.root / 'uwsgi'}";
    scgi_temp_path "{self.root / 'scgi'}";
    include "{self.root / 'monitor.conf'}";
}}
''', encoding='utf-8')
        self.command = [NGINX, '-p', str(self.root) + '/', '-c', str(self.config)]
        checked = subprocess.run(self.command + ['-t'], capture_output=True, text=True, timeout=10)
        self.assertEqual(checked.returncode, 0, checked.stderr)
        self.process = subprocess.Popen(self.command + ['-g', 'daemon off;'], stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
        self.addCleanup(self.close_nginx)
        # Only this isolated listener uses a self-signed certificate.
        self.tls = ssl._create_unverified_context()
        deadline = time.monotonic() + 5
        while time.monotonic() < deadline:
            if self.process.poll() is not None:
                self.fail(self.process.stderr.read().decode())
            try:
                status, _, _ = self.request('/')
                if status == 200:
                    return
            except (OSError, http.client.HTTPException):
                pass
            time.sleep(0.02)
        self.fail('isolated nginx did not become ready')

    def close_nginx(self):
        if self.process.poll() is None:
            self.process.terminate()
            try:
                self.process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                self.process.kill()
                self.process.wait(timeout=5)
        self.process.stderr.close()

    def close_backend(self):
        self.backend.stopping.set()
        self.backend.shutdown()
        self.backend.server_close()
        self.backend_thread.join(timeout=5)

    def connect(self):
        return http.client.HTTPSConnection('127.0.0.1', self.port, timeout=3, context=self.tls)

    def request(self, path, headers=None):
        connection = self.connect()
        try:
            connection.request('GET', path, headers={'Host': self.authority, **(headers or {})})
            response = connection.getresponse()
            return response.status, dict(response.getheaders()), response.read()
        finally:
            connection.close()

    def stream(self, path):
        connection = self.connect()
        self.addCleanup(connection.close)
        connection.request('GET', path, headers={'Host': self.authority})
        response = connection.getresponse()
        self.addCleanup(response.close)
        self.assertEqual(response.status, 200)
        self.assertEqual(response.readline(), b': ready\n')
        return response

    def assert_feeds_compressed(self, host):
        accept = {'Host': host, 'Accept-Encoding': 'gzip'}
        status, headers, body = self.request('/api/public/v1/nodes', accept)
        self.assertEqual((status, headers.get('Content-Encoding')), (200, 'gzip'))
        self.assertEqual(zlib.decompress(body, 16 + zlib.MAX_WBITS), SNAPSHOT)
        connection = self.connect()
        self.addCleanup(connection.close)
        connection.request('GET', '/events/public', headers=accept)
        response = connection.getresponse()
        self.addCleanup(response.close)
        self.assertEqual((response.status, response.getheader('Content-Encoding')), (200, 'gzip'))
        # Frames this small would take minutes to fill a compression buffer,
        # so reading two of them before the connection's three-second timeout
        # shows that nginx sends each frame as it arrives.
        inflate, frames = zlib.decompressobj(16 + zlib.MAX_WBITS), b''
        while b': keepalive' not in frames:
            chunk = response.read1(4096)
            self.assertTrue(chunk, 'the stream ended')
            frames += inflate.decompress(chunk)
        self.assertTrue(frames.startswith(b': ready\n\n'), frames)

    def test_overview_rejects_untrusted_sources(self):
        for path in ('/', '/admin/', '/api/public/v1/nodes', '/events/public'):
            self.assertEqual(self.request(path, {'Host': 'status.example.invalid', 'X-Forwarded-For': '192.0.2.3'})[0], 403)

    def test_overview_allowed_gateway(self):
        status, headers, _ = self.request('/api/overview/v1/regions', {
            'Host': 'status.example.invalid', 'Authorization': 'Basic fixture', 'Cookie': 'test=fixture',
        })
        self.assertEqual(status, 200)
        self.assertEqual(headers['X-Has-Credentials'], 'False')
        self.assert_feeds_compressed('status.example.invalid')

    def test_only_overview_reads_public_feeds(self):
        for path in ('/api/public/v1/nodes', '/events/public'):
            self.assertEqual(self.request(path, {'X-Forwarded-For': '192.0.2.10'})[0], 403)
        self.assertEqual(self.request('/admin/')[0], 200)

    def test_workload_hostname_and_upgrade_survive(self):
        host = 'demo.hk.example.invalid'
        self.assertEqual(self.request('/demo', {'Host': host})[1]['X-Observed-Host'], host)
        status, headers, _ = self.request('/agent/v1/ws', {
            'Host': host, 'Upgrade': 'websocket', 'Connection': 'Upgrade',
            'Sec-WebSocket-Version': '13', 'Sec-WebSocket-Key': 'dGhlIHNhbXBsZSBub25jZQ==',
        })
        self.assertEqual(status, 101)
        self.assertEqual(headers['X-Observed-Host'], host)

    def test_oauth_source_limit_cannot_be_bypassed_with_forwarded_header(self):
        path = '/api/admin/v1/auth/github'
        statuses = [self.request(path, {'X-Forwarded-For': f'198.51.100.{i}'})[0] for i in range(1, 4)]
        self.assertEqual(statuses, [200, 200, 429])
        # The callback has its own budget: exhausted initiations do not block
        # it, and it is limited by connecting source in the same way.
        callback = path + '/callback?code=fixture&state=fixture'
        status, headers, body = self.request(callback)
        self.assertEqual(status, 200)
        self.assertEqual(body, b'proxied\n')
        self.assertEqual(headers['X-Observed-Host'], self.authority)
        statuses = [self.request(callback, {'X-Forwarded-For': f'198.51.100.{i}'})[0] for i in range(1, 3)]
        self.assertEqual(statuses, [200, 429])

    def test_public_sse_fifth_connection_is_rejected_without_blocking_admin(self):
        for _ in range(4):
            self.stream('/events/public')
        self.assertEqual(self.request('/events/public')[0], 429)
        # The admin page reads its snapshot with ordinary requests, which the
        # stream limit does not count.
        self.assertEqual(self.request('/api/admin/v1/nodes')[0], 200)

    def test_public_feeds_are_compressed_and_answers_behind_the_login_are_not(self):
        self.assert_feeds_compressed(self.authority)
        # A client that does not ask for compression gets the snapshot as is.
        status, headers, body = self.request('/api/public/v1/nodes')
        self.assertEqual((status, headers.get('Content-Encoding'), body), (200, None, SNAPSHOT))
        status, headers, body = self.request('/api/admin/v1/nodes', {'Accept-Encoding': 'gzip'})
        self.assertEqual((status, headers.get('Content-Encoding'), body), (200, None, SNAPSHOT))

    def test_public_api_requests_are_rate_limited(self):
        statuses = [self.request('/api/public/v1/nodes')[0] for _ in range(40)]
        self.assertEqual(statuses[0], 200)
        self.assertIn(429, statuses)
        self.assertTrue(set(statuses) <= {200, 429})

    def test_install_directory_is_served_and_registration_is_rate_limited(self):
        status, _, body = self.request('/install/agent.sh')
        self.assertEqual((status, body), (200, b'install script fixture\n'))
        # Only the install directory is exposed, not the package around it.
        self.assertEqual(self.request('/install/missing')[0], 404)
        self.assertNotIn(b'outside', self.request('/install/../server.toml')[2])
        statuses = [self.request('/agent/v1/enroll')[0] for _ in range(8)]
        self.assertEqual(statuses[:6], [200] * 6)
        self.assertEqual(statuses[6:], [429, 429])
        # Sessions of the nodes already installed do not share that budget.
        self.assertEqual(self.request('/agent/v1/ws', {
            'Upgrade': 'websocket', 'Connection': 'Upgrade',
            'Sec-WebSocket-Version': '13', 'Sec-WebSocket-Key': 'dGhlIHNhbXBsZSBub25jZQ==',
        })[0], 101)

    def test_wss_upgrade_and_host_are_forwarded(self):
        status, headers, _ = self.request('/agent/v1/ws', {
            'Upgrade': 'websocket', 'Connection': 'Upgrade',
            'Sec-WebSocket-Version': '13', 'Sec-WebSocket-Key': 'dGhlIHNhbXBsZSBub25jZQ==',
        })
        self.assertEqual(status, 101)
        self.assertEqual(headers['Sec-WebSocket-Accept'], 's3pPLMBiTxaQ9kYGzzhZRbK+xOo=')
        self.assertEqual(headers['X-Observed-Host'], self.authority)


if __name__ == '__main__':
    unittest.main()
