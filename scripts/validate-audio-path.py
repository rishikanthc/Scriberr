"""Isolate preprocessing and result handling using a capturing loopback relay.

For offline Parakeet only. Captures the actual multipart file Scriberr sends,
compares PCM with the original, then sends the original with identical request
options directly to the same upstream. Keeps only hashes/comparison metadata in
the report. Requires mono 16 kHz PCM16 input for a bit-exact PCM comparison.
"""
import argparse
import email.parser
import email.policy
import hashlib
import http.server
import io
import json
import os
import pathlib
import threading
import urllib.request
import urllib.error
import wave
from validation_support import App


def digest(data):
    return hashlib.sha256(data).hexdigest()


def pcm(data):
    with wave.open(io.BytesIO(data), 'rb') as wav:
        assert (wav.getnchannels(), wav.getframerate(), wav.getsampwidth()) == (1, 16000, 2)
        return wav.readframes(wav.getnframes())


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--config', required=True, type=pathlib.Path)
    parser.add_argument('--audio', required=True, type=pathlib.Path)
    parser.add_argument('--output', required=True, type=pathlib.Path)
    parser.add_argument('--model', default='parakeet-tdt-vad')
    parser.add_argument('--baseline-results', type=pathlib.Path)
    args = parser.parse_args()
    config = json.loads(args.config.read_text())
    assert next(m for m in config['models'] if m['id'] == args.model)['mode'] == 'offline'
    original = args.audio.read_bytes()
    original_pcm = pcm(original)
    settings = config['inference']
    base = settings['base_url'].rstrip('/') + (settings.get('proxy_prefix', '').rstrip('/') + '/' + args.model
                                                if settings.get('proxy_prefix') else '')
    captured = {}

    class Relay(http.server.BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def forward(self):
            length = int(self.headers.get('Content-Length', 0))
            body = self.rfile.read(length) if self.command == 'POST' else None
            headers = {key: self.headers[key] for key in ('Content-Type', 'Authorization') if key in self.headers}
            req = urllib.request.Request(base + self.path, data=body, method=self.command, headers=headers)
            try:
                response = urllib.request.urlopen(req, timeout=300)
            except urllib.error.HTTPError as error:
                response = error
            with response:
                payload = response.read(16*1024*1024 + 1)
                assert len(payload) <= 16*1024*1024
                if self.command == 'POST':
                    assert length > 0 and len(body) == length
                    message = email.parser.BytesParser(policy=email.policy.default).parsebytes(
                        ('Content-Type: ' + headers['Content-Type'] + '\r\nMIME-Version: 1.0\r\n\r\n').encode() + body)
                    fields = {part.get_param('name', header='content-disposition'): part.get_payload(decode=True)
                              for part in message.iter_parts()}
                    captured.update(body=body, fields=fields, content_type=headers['Content-Type'],
                                    response=json.loads(payload), status=response.code,
                                    authorization=headers.get('Authorization', ''))
                self.send_response(response.code)
                self.send_header('Content-Type', response.headers.get('Content-Type', 'application/json'))
                self.send_header('Content-Length', str(len(payload)))
                self.end_headers()
                self.wfile.write(payload)

        do_GET = forward
        do_POST = forward

    server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Relay)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    config['inference'] = dict(settings, base_url=f'http://127.0.0.1:{server.server_port}', proxy_prefix='', control_url='')
    try:
        with App(config) as app:
            app.profile(args.model)
            uploaded = app.upload(original)
            run = app.terminal(uploaded['transcription_run_id'], 600)
            assert run['status'] == 'succeeded', run
            app.preserved(uploaded, original)
            stored = app.request('GET', '/api/v1/transcriptions/' + run['id'] + '/transcript')
            stored_words, cursor = [], None
            while True:
                page = app.request('GET', '/api/v1/transcriptions/' + run['id'] + '/words?limit=100' +
                                   (('&cursor=' + str(cursor)) if cursor is not None else ''))
                stored_words.extend(page['items'])
                cursor = page['next_cursor']
                if cursor is None: break
            prepared = captured['fields']['file']
            prepared_pcm = pcm(prepared)
            upstream = captured['response']
            rate = upstream['sample_rate']
            word_match = len(stored_words) == len(upstream['words']) and all(
                a['word'] == b['word'] and a['start_ms'] == b['start_sample']*1000//rate and
                a['end_ms'] == b['end_sample']*1000//rate for a,b in zip(stored_words,upstream['words']))
            # Preserve the exact model/options/stream fields; swap only file bytes.
            body = captured['body']
            offset = body.index(prepared)
            original_body = body[:offset] + original + body[offset+len(prepared):]
            req = urllib.request.Request(base + '/v1/audio/transcriptions/details', data=original_body,
                                         headers={'Content-Type': captured['content_type'],
                                                  'Authorization': captured['authorization']})
            with urllib.request.urlopen(req, timeout=300) as response:
                direct = json.load(response)
            report = {
                'model': args.model, 'original_file_sha256': digest(original),
                'prepared_file_sha256': digest(prepared), 'pcm_samples': len(original_pcm)//2,
                'original_pcm_sha256': digest(original_pcm), 'prepared_pcm_sha256': digest(prepared_pcm),
                'pcm_bit_identical': original_pcm == prepared_pcm,
                'request_options': json.loads(captured['fields']['options']),
                'stored_text_equals_raw_upstream': stored['text'] == upstream['text'],
                'stored_word_text_and_timestamps_match_upstream': word_match,
                'direct_original_text_equals_prepared_text': direct['text'] == upstream['text'],
                'direct_original_words_equal_prepared_words': direct['words'] == upstream['words'],
                'stored_text_sha256': digest(stored['text'].encode()),
                'direct_original_text_sha256': digest(direct['text'].encode()),
                'original_bytes_preserved': True,
            }
            if args.baseline_results:
                baseline = next(r for r in json.loads(args.baseline_results.read_text()) if r['model'] == args.model)
                report['text_equals_previous_unrelayed_scriberr_run'] = baseline['text'] == stored['text']
            args.output.write_text(json.dumps(report, indent=2))
            print(json.dumps(report), flush=True)
            assert report['pcm_bit_identical'] and report['stored_text_equals_raw_upstream'] and word_match
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=5)


if __name__ == '__main__':
    main()
