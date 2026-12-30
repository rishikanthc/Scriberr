"""Kill real Scriberr subprocesses against a deterministic HTTP fault server.

No shared deployment is changed. This validates application recovery, not the
behavior of a real audio.cpp process. Run after `make build`.
"""
import argparse
import http.server
import json
import socket
import threading
import time
from validation_support import App, silence

MODEL = {'id': 'parakeet-tdt', 'family': 'parakeet_tdt', 'mode': 'offline'}


class FaultServer(http.server.ThreadingHTTPServer):
    daemon_threads = True

    def __init__(self):
        super().__init__(('127.0.0.1', 0), Handler)
        self.entered = threading.Event()
        self.release = threading.Event()
        self.finished = threading.Event()
        self.calls = 0
        self.mode = 'success'
        self.loaded = True


class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def reply(self, payload):
        data = json.dumps(payload).encode()
        try:
            self.send_response(200)
            self.send_header('Content-Type', 'application/json')
            self.send_header('Content-Length', str(len(data)))
            self.end_headers()
            self.wfile.write(data)
        except (BrokenPipeError, ConnectionResetError):
            pass

    def do_GET(self):
        if self.path == '/health':
            self.reply({'status': 'ok', 'version': 'fault-fixture', 'ui_management': True})
        elif self.path == '/v1/models':
            self.reply({'data': [dict(MODEL, loaded=self.server.loaded)]})
        else:
            self.send_error(404)

    def do_POST(self):
        # Go's pipe multipart writer uses chunked transfer coding.
        if self.headers.get('Transfer-Encoding') == 'chunked':
            while True:
                size = int(self.rfile.readline().split(b';')[0], 16)
                if not size:
                    self.rfile.readline()
                    break
                self.rfile.read(size)
                self.rfile.read(2)
        else:
            self.rfile.read(int(self.headers.get('Content-Length', 0)))
        server = self.server
        if self.path != '/v1/audio/transcriptions/details':
            self.send_error(404)
            return
        server.calls += 1
        server.entered.set()
        if server.mode != 'success':
            server.release.wait(30)
        if server.mode == 'disconnect':
            self.connection.shutdown(socket.SHUT_RDWR)
            self.connection.close()
        else:
            server.loaded = True
            self.reply({'text': 'fixture result', 'sample_rate': 16000, 'words': []})
        server.finished.set()


def exercise(name, binary):
    upstream = FaultServer()
    thread = threading.Thread(target=upstream.serve_forever, daemon=True)
    thread.start()
    cfg = {'models': [MODEL], 'queue_per_user': 2, 'queue_global': 2,
           'inference': {'base_url': f'http://127.0.0.1:{upstream.server_port}', 'timeout_seconds': 60}}
    audio = silence(2)
    try:
        with App(cfg, binary) as app:
            profile = app.profile()
            if name == 'queue_pressure':
                app.dispatch(paused=True)
                uploads = [app.upload(audio) for _ in range(3)]
                assert [app.run(u['transcription_run_id'])['status'] for u in uploads] == ['queued', 'queued', 'failed']
                assert app.run(uploads[2]['transcription_run_id'])['error_code'] == 'queue_limit_exceeded'
                app.request('POST', '/api/v1/media/' + uploads[0]['id'] + '/transcriptions',
                            {'profile_id': profile['id']}, expected=429)
                app.stop(kill=True)
                app.start()
                assert upstream.calls == 0
                app.dispatch()
                for u in uploads[:2]:
                    assert app.terminal(u['transcription_run_id'])['status'] == 'succeeded'
                for u in uploads:
                    app.preserved(u, audio)
                    runs = app.request('GET', '/api/v1/media/' + u['id'] + '/transcriptions')['items']
                    assert len(runs) == 1
                assert upstream.calls == 2
            else:
                upstream.mode = 'disconnect' if name == 'upstream_disconnect' else 'hold'
                uploaded = app.upload(audio)
                run_id = uploaded['transcription_run_id']
                assert upstream.entered.wait(15), 'inference did not arrive'
                queued = app.upload(audio)
                if name == 'kill_inference':
                    app.stop(kill=True)
                    app.start()
                elif name == 'graceful_shutdown':
                    app.stop()
                    app.start()
                elif name == 'cancel_inference':
                    app.request('POST', '/api/v1/transcriptions/' + run_id + '/cancel')
                    app.terminal(run_id)
                upstream.release.set()
                assert upstream.finished.wait(5)
                result = app.terminal(run_id)
                assert result['status'] == ('cancelled' if name == 'cancel_inference' else 'failed'), result
                state = app.request('GET', '/api/v1/admin/inference')
                assert state['uncertain'] and not state['in_flight'], state
                app.dispatch(expected=409)
                app.no_result(run_id)
                time.sleep(1.5)
                assert app.run(queued['transcription_run_id'])['status'] == 'queued'
                assert upstream.calls == 1
                # Reconciliation is safe here: fixture explicitly signaled remote completion.
                upstream.mode = 'success'
                app.dispatch(acknowledge=True)
                assert app.terminal(queued['transcription_run_id'])['status'] == 'succeeded'
                retry_route = '/api/v1/transcriptions/' + run_id + '/retry'
                retry = app.request('POST', retry_route, headers={'Idempotency-Key': 'validation-retry'})
                again = app.request('POST', retry_route, headers={'Idempotency-Key': 'validation-retry'})
                assert retry['id'] == again['id'] and retry['id'] != run_id
                assert app.terminal(retry['id'])['status'] == 'succeeded'
                assert upstream.calls == 3
                app.no_result(run_id)
                for u in [uploaded, queued]:
                    app.preserved(u, audio)
                assert len(app.request('GET', '/api/v1/media/' + uploaded['id'] + '/transcriptions')['items']) == 2
                app.stop(kill=True)
                app.start()
                assert app.run(retry['id'])['status'] == 'succeeded'
                assert app.run(run_id)['status'] == result['status']
            print(json.dumps({'scenario': name, 'status': 'passed', 'upstream_requests': upstream.calls}), flush=True)
    finally:
        upstream.release.set()
        upstream.shutdown()
        upstream.server_close()
        thread.join(timeout=5)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--binary', default='bin/scriberr')
    args = parser.parse_args()
    for scenario in ['kill_inference', 'graceful_shutdown', 'cancel_inference', 'upstream_disconnect', 'queue_pressure']:
        exercise(scenario, args.binary)
