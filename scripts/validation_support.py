"""Isolated subprocess/HTTP helpers for opt-in development validation."""
import http.cookiejar
import io
import json
import os
import pathlib
import secrets
import socket
import subprocess
import tempfile
import time
import urllib.error
import urllib.request
import wave


def wait_for(fn, timeout=30, description='condition'):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        result = fn()
        if result:
            return result
        time.sleep(.1)
    raise AssertionError('Timed out: ' + description)


def silence(seconds=1):
    out = io.BytesIO()
    with wave.open(out, 'wb') as wav:
        wav.setnchannels(1)
        wav.setsampwidth(2)
        wav.setframerate(16000)
        wav.writeframes(bytes(32000 * seconds))
    return out.getvalue()


class App:
    def __init__(self, config, binary='bin/scriberr'):
        self.tmp = tempfile.TemporaryDirectory(prefix='scriberr-validation-')
        self.root = pathlib.Path(self.tmp.name)
        self.binary = str(pathlib.Path(binary).resolve())
        self.env = {k: v for k, v in os.environ.items() if not k.startswith('SCRIBERR_')}
        for key in ('SCRIBERR_ASR_API_KEY', 'SCRIBERR_ASR_KEY_FILE'):
            if key in os.environ:
                self.env[key] = os.environ[key]
        with socket.socket() as sock:
            sock.bind(('127.0.0.1', 0))
            port = sock.getsockname()[1]
        self.base = f'http://127.0.0.1:{port}'
        config = dict(config, data_dir=str(self.root / 'data'), listen=f'127.0.0.1:{port}',
                      origin=self.base, development=True)
        self.path = self.root / 'config.json'
        self.path.write_text(json.dumps(config))
        self.password = secrets.token_urlsafe(24)
        self.opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
        self.log = (self.root / 'server.log').open('wb')
        self.proc = None
        result = subprocess.run([self.binary, 'create-admin', '--config', str(self.path),
                                 '--username', 'validation', '--password-stdin'],
                                input=self.password + '\n', capture_output=True, text=True, env=self.env)
        if result.returncode:
            self.close()
            raise RuntimeError('Validation bootstrap failed')

    def request(self, method, route, data=None, content_type='application/json', headers=None, expected=None):
        body = json.dumps(data).encode() if data is not None and content_type == 'application/json' else data
        req = urllib.request.Request(self.base + route, data=body, method=method,
                                     headers={'X-Scriberr-Request': '1', 'Content-Type': content_type, **(headers or {})})
        try:
            response = self.opener.open(req, timeout=30)
        except urllib.error.HTTPError as error:
            response = error
        with response:
            payload = response.read()
            value = json.loads(payload) if 'application/json' in response.headers.get('Content-Type', '') else payload
            if expected is not None:
                assert response.code == expected, (route, response.code, value)
            elif response.code >= 400:
                raise AssertionError((route, response.code, value))
            return value

    def start(self):
        self.proc = subprocess.Popen([self.binary, 'serve', '--config', str(self.path)],
                                     env=self.env, stdout=self.log, stderr=self.log)
        def ready():
            if self.proc.poll() is not None:
                raise AssertionError('Validation server exited; log: ' + (self.root / 'server.log').read_text())
            try:
                return self.request('GET', '/health/ready')
            except (OSError, urllib.error.URLError):
                return False
        wait_for(ready, description='Scriberr ready')
        self.request('POST', '/api/v1/session', {'username': 'validation', 'password': self.password})
        return self

    def stop(self, kill=False):
        if self.proc and self.proc.poll() is None:
            self.proc.kill() if kill else self.proc.terminate()
            try:
                self.proc.wait(timeout=35)
            except subprocess.TimeoutExpired:
                self.proc.kill()
                self.proc.wait()
                raise
        self.proc = None

    def close(self):
        try:
            self.stop()
        finally:
            self.log.close()
            self.tmp.cleanup()

    def __enter__(self):
        return self.start()

    def __exit__(self, *exc):
        self.close()

    def profile(self, model='parakeet-tdt', options=None):
        result = self.request('POST', '/api/v1/transcription-profiles',
                              {'name': secrets.token_hex(8), 'model_id': model,
                               'options': options or {'word_timestamps': True}})
        self.request('PUT', '/api/v1/me/preferences',
                     {'auto_transcribe': True, 'default_profile_id': result['id']})
        return result

    def upload(self, audio, name='validation.wav'):
        boundary = 'scriberr-' + secrets.token_hex(16)
        body = (f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="{name}"\r\n'
                'Content-Type: application/octet-stream\r\n\r\n').encode() + audio + f'\r\n--{boundary}--\r\n'.encode()
        return self.request('POST', '/api/v1/media', body, 'multipart/form-data; boundary=' + boundary)

    def run(self, run_id):
        return self.request('GET', '/api/v1/transcriptions/' + run_id)

    def terminal(self, run_id, timeout=120):
        return wait_for(lambda: (r if (r := self.run(run_id))['status'] in
                                 ('failed', 'succeeded', 'cancelled') else None), timeout, 'terminal run')

    def dispatch(self, paused=False, acknowledge=False, expected=204):
        return self.request('PUT', '/api/v1/admin/inference/dispatch',
                            {'paused': paused, 'acknowledge_uncertain': acknowledge}, expected=expected)

    def preserved(self, uploaded, audio):
        assert self.request('GET', '/api/v1/media/' + uploaded['id'] + '/content') == audio

    def no_result(self, run_id):
        self.request('GET', '/api/v1/transcriptions/' + run_id + '/transcript', expected=409)
