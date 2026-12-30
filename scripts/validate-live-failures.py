"""Opt-in disruptive shared-ASR tests. Restarts only the explicitly supplied service.

Requires a long local recording and an explicit restart command as a JSON argv
array. Uses temporary Scriberr data. Do not run while unrelated jobs matter.
"""
import argparse
import concurrent.futures
import json
import os
import pathlib
import subprocess
import time
import urllib.request
import urllib.error
from validation_support import App, wait_for


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--config', required=True, type=pathlib.Path)
    parser.add_argument('--audio', required=True, type=pathlib.Path)
    parser.add_argument('--output', required=True, type=pathlib.Path)
    parser.add_argument('--restart-command-json', required=True)
    parser.add_argument('--interrupt-command-json', required=True, help='Explicit hard-interruption argv; graceful restart may drain active inference')
    parser.add_argument('--scenarios', nargs='+', choices=['kill_scriberr','cancel_long_job','interrupt_audio_cpp','external_client'], default=['kill_scriberr','cancel_long_job','interrupt_audio_cpp','external_client'])
    parser.add_argument('--binary', default='bin/scriberr')
    parser.add_argument('--model', default='parakeet-tdt-vad')
    parser.add_argument('--active-delay-seconds', type=float, default=20, help='Allow the large upload to reach upstream before fault injection; run must still be active afterward')
    args = parser.parse_args()
    command = json.loads(args.restart_command_json)
    assert isinstance(command, list) and command and all(isinstance(x, str) for x in command)
    interrupt_command = json.loads(args.interrupt_command_json)
    assert isinstance(interrupt_command, list) and interrupt_command and all(isinstance(x, str) for x in interrupt_command)
    config = json.loads(args.config.read_text())
    model = next(x for x in config['models'] if x['id'] == args.model)
    upstream = config['inference']
    key = os.environ.get('SCRIBERR_ASR_API_KEY', '')
    key_file = os.environ.get('SCRIBERR_ASR_KEY_FILE', upstream.get('api_key_file'))
    if key_file:
        key = pathlib.Path(key_file).read_text().strip()
    base = upstream.get('control_url') or (upstream['base_url'].rstrip('/') +
           (upstream.get('proxy_prefix', '').rstrip('/') + '/' + args.model if upstream.get('proxy_prefix') else ''))

    def remote(method, route, payload=None):
        req = urllib.request.Request(base + route, method=method,
                                     data=json.dumps(payload).encode() if payload is not None else None,
                                     headers={'Authorization': 'Bearer ' + key, 'Content-Type': 'application/json'})
        with urllib.request.urlopen(req, timeout=180) as response:
            return json.load(response)

    initial = remote('GET', '/v1/models')['data']
    initially_loaded = {m['id'] for m in initial if m['loaded']}
    assert args.model in initially_loaded, 'selected model must initially be loaded'
    audio = args.audio.read_bytes()
    results = []
    def save(row):
        results.append(row)
        args.output.write_text(json.dumps(results, indent=2))
        print(json.dumps(row), flush=True)

    def restart(force=False):
        p = subprocess.run(interrupt_command if force else command, capture_output=True, text=True, timeout=180)
        assert p.returncode == 0, 'Explicit ASR restart command failed'
        def ready():
            try:
                return remote('GET', '/health').get('status') == 'ok' and initially_loaded.issubset(
                    {m['id'] for m in remote('GET', '/v1/models')['data'] if m['loaded']})
            except (OSError, urllib.error.URLError):
                return False
        wait_for(ready, 180, 'ASR restarted and initial models loaded')

    with App(config, args.binary) as app:
        app.profile(args.model)
        for scenario in [s for s in args.scenarios if s != 'external_client']:
            uploaded = app.upload(audio)
            run_id = uploaded['transcription_run_id']
            def active():
                r = app.run(run_id)
                assert r['status'] not in ('succeeded', 'failed', 'cancelled'), r
                return r.get('phase') == 'transcribing' and app.request('GET', '/api/v1/admin/inference')['in_flight']
            wait_for(active, 60, 'long inference active')
            time.sleep(args.active_delay_seconds)
            assert app.run(run_id)['status'] == 'running', 'recording finished before injection'
            if scenario == 'kill_scriberr':
                app.stop(kill=True)
                app.start()
            elif scenario == 'cancel_long_job':
                app.request('POST', '/api/v1/transcriptions/' + run_id + '/cancel')
            else:
                restart(force=True)
            run = app.terminal(run_id, 120)
            assert run['status'] == ('cancelled' if scenario == 'cancel_long_job' else 'failed'), run
            state = app.request('GET', '/api/v1/admin/inference')
            assert state['uncertain'], state
            app.dispatch(expected=409)
            app.no_result(run_id)
            app.preserved(uploaded, audio)
            assert len(app.request('GET', '/api/v1/media/' + uploaded['id'] + '/transcriptions')['items']) == 1
            # Reset only audio.cpp to establish that abandoned remote work has ended.
            if scenario != 'interrupt_audio_cpp':
                restart()
            app.dispatch(acknowledge=True)
            save({'scenario': scenario, 'model': args.model, 'injection_delay_seconds': args.active_delay_seconds, 'status': 'passed', 'run_status': run['status'],
                  'error_code': run.get('error_code'), 'original_bytes_preserved': True,
                  'no_duplicate_run_rows': True, 'reconciliation': 'explicit audio.cpp restart + health and residency checks'})

        if 'external_client' not in args.scenarios:
            return
        # A genuinely separate HTTP client changes residency while Scriberr's
        # queue is paused. Resuming must tolerate that externally unloaded model.
        app.dispatch(paused=True)
        uploaded = app.upload(audio)
        try:
            result = remote('POST', '/v1/tasks/unload_models', {'model_ids': [args.model]})
            assert args.model in result['unloaded']
            observed = app.request('GET', '/api/v1/transcription-models')['items']
            assert not next(m for m in observed if m['id'] == args.model)['loaded']
            result = remote('POST', '/v1/models/load', model['registration'])
            assert result['id'] == args.model and result['loaded']
            result = remote('POST', '/v1/tasks/unload_models', {'model_ids': [args.model]})
            assert args.model in result['unloaded']
            app.dispatch()
            run_id = uploaded['transcription_run_id']
            wait_for(lambda: app.run(run_id).get('phase') == 'transcribing' and
                     app.request('GET', '/api/v1/admin/inference')['in_flight'], 60, 'concurrent lifecycle boundary')
            time.sleep(args.active_delay_seconds)
            assert app.run(run_id)['status'] == 'running'
            with concurrent.futures.ThreadPoolExecutor(max_workers=1) as pool:
                pending = pool.submit(remote, 'POST', '/v1/tasks/unload_models', {'model_ids': [args.model]})
                run = app.terminal(run_id, 1900)
                outcome = pending.result(timeout=180)
            assert run['status'] == 'succeeded', run
            assert args.model in outcome['unloaded'], outcome
            loaded = remote('POST', '/v1/models/load', model['registration'])
            assert loaded['id'] == args.model and loaded['loaded']
            app.preserved(uploaded, audio)
            assert len(app.request('GET', '/api/v1/media/' + uploaded['id'] + '/transcriptions')['items']) == 1
            save({'scenario': 'external_client_load_unload_then_inference', 'status': 'passed',
                  'original_bytes_preserved': True, 'transparent_reload': True, 'concurrent_external_unload': 'completed; active transcription succeeded',
                  'external_reload': 'passed'})
        finally:
            observed = remote('GET', '/v1/models')['data']
            if not next(m for m in observed if m['id'] == args.model)['loaded']:
                remote('POST', '/v1/models/load', model['registration'])
        final = remote('GET', '/v1/models')['data']
        assert initially_loaded.issubset({m['id'] for m in final if m['loaded']})
        save({'scenario': 'final_health_and_residency', 'status': 'passed',
              'health': remote('GET', '/health')['status'], 'initial_loaded_models_restored': True})


if __name__ == '__main__':
    main()
