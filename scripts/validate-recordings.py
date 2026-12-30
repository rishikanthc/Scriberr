"""Evaluate a local reference corpus through real Scriberr upload/profile/ASR APIs.

Manifest: array of {id,path,reference,language,source,reference_words?}.
reference_words entries: {word,start_ms,end_ms}. Reports contain transcript text;
keep them private for private recordings. No model lifecycle changes are made.
"""
import argparse
import difflib
import hashlib
import json
import pathlib
import statistics
import subprocess
import threading
import time
import unicodedata
from validation_support import App


def tokens(text):
    normalized = unicodedata.normalize('NFKC', text).casefold()
    return ''.join(c if c.isalnum() or c.isspace() else ' ' for c in normalized).split()


def edit_distance(ref, hyp):
    prev = list(range(len(hyp) + 1))
    for i, word in enumerate(ref, 1):
        row = [i]
        for j, other in enumerate(hyp, 1):
            row.append(min(row[-1] + 1, prev[j] + 1, prev[j-1] + (word != other)))
        prev = row
    return prev[-1]


def alignment(reference, hypothesis):
    # Monotonic lexical anchors; not a forced aligner. Repetitions/overlap make
    # these conditional error estimates, so always report anchor coverage.
    def expand(words):
        return [(t, w) for w in words for t in tokens(w['word'])]
    ref, hyp = expand(reference), expand(hypothesis)
    matcher = difflib.SequenceMatcher(None, [x[0] for x in ref], [x[0] for x in hyp], autojunk=False)
    starts, ends = [], []
    for a, b, n in matcher.get_matching_blocks():
        for i in range(n):
            starts.append(abs(ref[a+i][1]['start_ms'] - hyp[b+i][1]['start_ms']))
            ends.append(abs(ref[a+i][1]['end_ms'] - hyp[b+i][1]['end_ms']))
    def summary(xs):
        return {'median_ms': statistics.median(xs), 'p95_ms': sorted(xs)[min(len(xs)-1, int(len(xs)*.95))]} if xs else None
    return {'matched_tokens': len(starts), 'reference_tokens': len(ref),
            'start_error': summary(starts), 'end_error': summary(ends),
            'method': 'monotonic exact-token anchors; conditional on matching text, not forced alignment'}


class MemorySampler:
    def __init__(self, app, ssh_target):
        self.app, self.ssh_target = app, ssh_target
        self.done = threading.Event()
        self.local = []
        self.remote = []
        self.threads = []

    def start(self):
        def local():
            while not self.done.is_set():
                p = subprocess.run(['ps', '-o', 'rss=', '-p', str(self.app.proc.pid)], capture_output=True, text=True)
                if p.returncode == 0 and p.stdout.strip():
                    self.local.append(int(p.stdout.strip()))
                self.done.wait(.25)
        def remote():
            command = ('pid=$(sudo -n docker inspect --format "{{.State.Pid}}" llm-audiocpp-1); '
                       'awk \'/^VmRSS:/ {print "rss_kib", $2}\' /proc/$pid/status; '
                       'nvidia-smi --query-gpu=memory.used --format=csv,noheader,nounits')
            while not self.done.is_set():
                p = subprocess.run(['ssh', '-o', 'BatchMode=yes', '-o', 'ConnectTimeout=5', self.ssh_target, command],
                                   capture_output=True, text=True, timeout=15)
                if p.returncode == 0:
                    lines = p.stdout.strip().splitlines()
                    self.remote.append({'time':time.time(), 'rss_kib': int(lines[0].split()[1]),
                                        'gpu_used_mib': [int(x) for x in lines[1:]]})
                self.done.wait(2)
        for fn in ([local, remote] if self.ssh_target else [local]):
            t = threading.Thread(target=fn, daemon=True)
            t.start()
            self.threads.append(t)

    def stop(self):
        self.done.set()
        for t in self.threads:
            t.join(timeout=16)
        return {'scriberr_peak_sampled_rss_kib': max(self.local, default=None),
                'audio_cpp_peak_sampled_rss_kib': max((x['rss_kib'] for x in self.remote), default=None),
                'gpu_peak_sampled_used_mib': max((max(x['gpu_used_mib']) for x in self.remote if x['gpu_used_mib']), default=None),
                'local_samples': len(self.local), 'remote_samples': len(self.remote),
                'note': 'sampled lower bounds; GPU usage is whole-device/shared, RSS excludes children'}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--config', required=True, type=pathlib.Path)
    parser.add_argument('--manifest', required=True, type=pathlib.Path)
    parser.add_argument('--output', required=True, type=pathlib.Path)
    parser.add_argument('--binary', default='bin/scriberr')
    parser.add_argument('--models', nargs='+', default=['parakeet-tdt', 'parakeet-tdt-vad', 'nemotron-asr'])
    parser.add_argument('--ids', nargs='+')
    parser.add_argument('--offline-chunk-mode', choices=['auto','fixed','vad','none'])
    parser.add_argument('--offline-chunk-seconds', type=float, help='VAD maximum duration; fixed windows use upstream session configuration')
    parser.add_argument('--monitor-ssh', help='Optional homelab host; reads RSS of llm-audiocpp-1 and whole GPU memory')
    args = parser.parse_args()
    if args.offline_chunk_seconds is not None and args.offline_chunk_mode != 'vad':
        parser.error('--offline-chunk-seconds requires --offline-chunk-mode vad')
    corpus = json.loads(args.manifest.read_text())
    if args.ids:
        corpus = [x for x in corpus if x['id'] in args.ids]
    assert corpus, 'empty corpus'
    results = []
    args.output.parent.mkdir(parents=True, exist_ok=True)
    with App(json.loads(args.config.read_text()), args.binary) as app:
        for model in args.models:
            options = {'word_timestamps': True}
            if args.offline_chunk_mode and next(m for m in json.loads(args.config.read_text())['models'] if m['id'] == model)['mode'] == 'offline':
                options['chunk_mode'] = args.offline_chunk_mode
                if args.offline_chunk_seconds is not None:
                    options['chunk_seconds'] = args.offline_chunk_seconds
            app.profile(model, options)
            for sample in corpus:
                path = pathlib.Path(sample['path'])
                audio = path.read_bytes()
                duration = float(subprocess.check_output(['ffprobe', '-v', 'error', '-show_entries', 'format=duration',
                                                          '-of', 'default=nw=1:nk=1', str(path)], text=True).strip())
                memory = MemorySampler(app, args.monitor_ssh)
                memory.start()
                start = time.monotonic()
                try:
                    upload = app.upload(audio, 'recording' + path.suffix)
                    run_id = upload['transcription_run_id']
                    run = app.terminal(run_id, timeout=1900)
                    elapsed = time.monotonic() - start
                finally:
                    usage = memory.stop()
                app.preserved(upload, audio)
                row = {'sample': sample['id'], 'model': model, 'options': options, 'source': sample.get('source'),
                       'sha256': hashlib.sha256(audio).hexdigest(), 'duration_seconds': duration,
                       'elapsed_seconds': round(elapsed, 3), 'real_time_factor': round(elapsed/duration, 4),
                       'status': run['status'], 'error_code':run.get('error_code'), 'memory': usage,
                       'original_bytes_preserved': True, 'provenance':run.get('provenance')}
                if run['status'] == 'succeeded':
                    print(json.dumps({'sample': sample['id'], 'model': model, 'inference_finished_seconds': round(elapsed, 3), 'next': 'score transcript and verify persistence'}), flush=True)
                    result = app.request('GET', '/api/v1/transcriptions/' + run_id + '/transcript')
                    words, cursor = [], None
                    while True:
                        page = app.request('GET', '/api/v1/transcriptions/' + run_id + '/words?limit=100' +
                                           (('&cursor=' + str(cursor)) if cursor is not None else ''))
                        words.extend(page['items'])
                        cursor = page.get('next_cursor')
                        if cursor is None or cursor == '': break
                    ref, hyp = tokens(sample['reference']), tokens(result['text'])
                    row.update(text=result['text'], reference_token_count=len(ref),
                               wer=edit_distance(ref, hyp)/len(ref) if ref else None,
                               word_count=len(words), words=words,
                               timestamp_invalid_count=sum(w['start_ms'] < 0 or w['end_ms'] < w['start_ms'] or
                                                           w['end_ms'] > duration*1000+100 for w in words),
                               timestamp_start_regressions=sum(b['start_ms'] < a['start_ms'] for a,b in zip(words,words[1:])))
                    if sample.get('reference_words'):
                        row['alignment'] = alignment(sample['reference_words'], words)
                    app.stop()
                    app.start()
                    assert app.request('GET', '/api/v1/transcriptions/' + run_id + '/transcript') == result
                    row['restart_persistence'] = True
                results.append(row)
                args.output.write_text(json.dumps(results, indent=2, ensure_ascii=False))
                print(json.dumps({k:v for k,v in row.items() if k not in ['text','words','provenance']}), flush=True)
                state = app.request('GET','/api/v1/admin/inference')
                if state['uncertain']:
                    raise RuntimeError('Upstream uncertain; stopped for reconciliation. Partial report saved.')


if __name__ == '__main__':
    main()
