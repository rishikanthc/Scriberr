# Backend speech and recovery validation — 2026-12-29

Development evidence on `core-rebuild`; no release, push, tag or registry publication. Tests used temporary local Scriberr data and the existing shared homelab audio.cpp service. Model weights, image and persistent deployment configuration were not changed in this round. The service was deliberately restarted for failure injection and reconciliation.

## Main findings

1. **The meeting's recognition errors originate upstream of Scriberr's audio/result handling.** A capturing relay observed the exact WAV sent by the real Scriberr worker. It was byte-for-byte identical to the original 39-minute recording, including all 37,527,894 PCM samples. Direct audio.cpp inference on the original produced exactly the same transcript and word timings as the prepared-input call and the earlier unrelayed Scriberr run. Stored transcript text and normalized timestamps matched the raw upstream response. This excludes preprocessing, dropped samples and transcript truncation in Scriberr for this specific recording. It does **not** distinguish base-model limitations from audio.cpp implementation/VAD behavior; that requires a controlled reference-engine comparison.
2. **A large-upload transport defect was found and fixed.** Unknown-length/chunked multipart uploads of the 75 MB recording encountered a gateway HTTP 502 peer connection reset. A known-length upload succeeded. The adapter now streams the file with an exact multipart `Content-Length`; only its small header/footer are buffered. A 75 MiB regression test checks declared length and transferred audio size. No automatic retry was added.
3. **Unchunked Parakeet is unsuitable for this long recording on this GPU.** A direct full-context request returned `cannot allocate graph activation workspace`; the server attempted approximately 86 GiB on a 24 GiB RTX A5000. VAD and explicit fixed-window processing succeeded after the transport fix.
4. **Upstream streaming tail timestamps can exceed the recording duration.** Two distant-microphone clips returned Nemotron token ends 130–400 ms beyond the input. Direct upstream calls reproduced the same offsets; normalization in Scriberr was exact. This remains an open issue for playback/export usability.
5. **Successful completion is not a quality acceptance decision.** Parakeet VAD's normalized WER was 18.0% on the full meeting, with actual omissions including a sentence near the start. Fixed-window Parakeet was worse at 21.2%; changing to fixed windows is not a demonstrated quality fix. Some errors concern acknowledgments and disfluencies, but they do not explain away the omissions.

Raw comparison hashes are in [audio-path.json](validation/2026-12-29/audio-path.json). Numeric run evidence is in [recordings.json](validation/2026-12-29/recordings.json). Full audio, reference transcripts and generated transcripts remain outside the repository in the temporary validation corpus/reports.

## Corpus and scoring

- Six clean [Google FLEURS](https://huggingface.co/datasets/google/fleurs) validation clips: rows 0 and 1 in `en_us`, `fr_fr`, and `de_de`; durations 6–16 seconds. Attribution: Google, CC BY 4.0. This is a tiny diagnostic set, not a benchmark.
- A controlled degradation of the first English clip: deterministic Gaussian noise at 10 dB whole-clip RMS SNR. This is synthetic noise, not a substitute for real-room audio.
- Two [Edinburgh AMI](https://huggingface.co/datasets/edinburghcstr/ami) single distant-microphone (`sdm`) test excerpts, rows 21 and 29.
- Full AMI ES2004b headset mix, 2,345.493 seconds (39:05), and a 60–120 second excerpt. The mix is **not** a distant-microphone recording despite the mirror's `sdm/` directory name. Audio and manual word annotations came from the [FluidInference AMI mirror](https://huggingface.co/datasets/FluidInference/ami-corpus-mirror), revision `722d8891643e1e4dc62cfd0d198fa05a1646c3cc`. Attribution: AMI Consortium / University of Edinburgh, Carletta et al., MLMI 2005, CC BY 4.0. The original Edinburgh download host was unreachable during acquisition.

[Corpus metadata and audio SHA-256 hashes](validation/2026-12-29/corpus.json) identify the exact samples. The FLEURS source repository revision observed during acquisition was `70bb2e84b976b7e960aa89f1c648e09c59f894dd`; viewer assets can use a separate conversion revision, so hashes are the definitive identity check when re-fetching.

WER uses Unicode NFKC, case folding, punctuation-to-spaces, and word-level Levenshtein distance. It does not normalize numbers into words, expand contractions consistently, remove fillers or apply an official AMI scoring recipe. Reference words from all speakers are ordered by start time; overlap makes a single ordered transcript ambiguous. Scores are diagnostic and not directly comparable to published leaderboard WERs.

Alignment uses monotonic exact-token matches against manual word times, reporting coverage and conditional median/p95 error. It is not forced alignment and does not measure the timing of omitted words. Nemotron returns token fragments; its alignment coverage and timing statistics are not directly comparable to Parakeet's word entries. All successful measured outputs had nonnegative ordered intervals and no start-time regressions. Parakeet outputs and the initial short/full-meeting set stayed within input duration plus 100 ms. The two additional distant-microphone clips exposed Nemotron tail timestamps beyond the audio end: maximum 6,880 ms for a 6,480 ms clip, and 6,240 ms for a 6,110 ms clip. Five token entries exceeded duration plus 100 ms across those two runs. Direct upstream calls reproduced exactly the same transcript and timestamps for both clips, confirming the offsets originate in audio.cpp/Nemotron rather than Scriberr conversion. [Timing attribution evidence](validation/2026-12-29/timing-attribution.json). This is an open alignment issue; the runs succeeded and the current adapter preserves these offsets rather than clamping them.

## Quality and performance

All profiles requested timestamps; no language hint was supplied. `parakeet-tdt` and `parakeet-tdt-vad` use the same FP16 Parakeet-TDT 0.6B v3 weights. The latter inherits the server's VAD configuration. `nemotron-asr` uses the configured FP16 Nemotron 3.5 ASR streaming model. Engine: audio.cpp `v0.9.10-preview`, git `0e4a6bb`.

| Test | Parakeet | Parakeet VAD | Nemotron |
| --- | ---: | ---: | ---: |
| Six clean clips, token-weighted WER | 7.1% | 5.8% | 10.3% |
| One 10 dB synthetic-noise clip, WER | 6.7% | 0.0% | 40.0% |
| One-minute meeting excerpt, WER | 13.0% | 17.4% | 20.0% |
| Two distant-microphone clips, token-weighted WER | 20.8% with explicit fixed mode | 20.8% | 25.0% |
| Full meeting, WER | 21.2% with explicit fixed mode | 18.0% | 21.6% |
| Full meeting, upload-to-terminal elapsed | 36.6 s with explicit fixed mode | 32.0 s | 67.2 s |
| Full meeting, elapsed/audio duration | 0.0156 | 0.0136 | 0.0287 |

Do not use the single noisy clip to rank models. Short clips took roughly 1–3 seconds end-to-end, which includes the worker's polling interval. Full-meeting timings include upload, preparation, upstream work and result persistence, but exclude later report scoring and restart verification. They are single-run measurements under shared-host conditions, not latency guarantees.

For the full meeting, Parakeet VAD matched 5,938 of 7,156 normalized reference tokens. On these anchors, start-time error was median 74 ms / p95 250 ms; end-time error was median 78 ms / p95 306 ms. Explicit fixed mode matched 5,696 tokens, with start-time median 80 ms / p95 260 ms. These matching-token counts are not a replacement for edit-distance WER.

Scriberr sampled peak RSS was approximately 150–151 MiB during the successful full-meeting runs. audio.cpp sampled RSS was approximately 1.61 GiB for VAD, 1.29 GiB for fixed windows and 1.00 GiB for Nemotron. GPU used memory was roughly 11.6–11.8 GiB, **including other processes and resident models**. Local RSS was sampled every 250 ms and upstream RSS/GPU usage roughly every 2–3 seconds over SSH. These are sampled lower bounds, not allocation high-water marks; short runs often had only one remote sample. RSS excludes Scriberr's FFmpeg child. No claim of leak-free sustained operation follows from these measurements.

## Failure recovery

The deterministic HTTP fixture runs actual Scriberr subprocesses and real FFmpeg. It passed all five scenarios after the transport fix:

- SIGKILL while inference is active: interrupted run fails, pending work survives, remote uncertainty blocks dispatch.
- Graceful Scriberr shutdown while inference is active: interrupted run fails and restarts consistently.
- Cancellation while the upstream deliberately holds a response: cancelled result cannot become successful later; uncertainty is retained.
- Upstream TCP disconnect after receiving the request: failed run, uncertainty quarantine, no silent retry.
- Queue saturation: two pending jobs remain queued across SIGKILL, a third automatic upload keeps its original and records `queue_limit_exceeded`, manual admission returns 429, and resuming produces exactly two upstream calls.

Each active-failure scenario also checks original download bytes, refusal to resume without acknowledgment, pending-job resumption after fixture-confirmed reconciliation, explicit retry with a stable idempotency key, upstream call counts, no duplicate run rows, no transcript for the failed/cancelled attempt, and persisted success across another restart.

Live tests on the full recording have verified forced Scriberr termination and long-job cancellation, with unchanged originals and no duplicate run rows. Early restart attempts during the `transcribing` phase still produced successful runs. That phase includes uploading to the gateway; a restart before gateway forwarding does not prove active engine work was interrupted. The later injection explicitly waits beyond the upload period and checks that the job remains running. The completed delayed tests used Nemotron with a 20-second wait after dispatch and a still-running check. Both cancellation and hard audio.cpp interruption yielded `upstream_response_incomplete`, demonstrating interruption of the streaming response rather than merely a pre-inference upload. They passed quarantine, preserved-original and no-duplicate-run checks.

The separate-client test passed all of the following: unload/load/unload while Scriberr's queue was paused; transparent reload when dispatch resumed; another unload request during active transcription; successful completion of that transcription; explicit reload afterward. Final upstream health was `ok` and all initially loaded models were restored. Results are in [live-failures.json](validation/2026-12-29/live-failures.json). This is one controlled concurrency scenario, not a soak test or a cross-client lock guarantee.

## Reproduction

Requires Go, Python 3, FFmpeg/ffprobe; no extra Python packages. Credentials use normal `SCRIBERR_ASR_API_KEY` / key-file configuration. Keep output reports private when using private recordings.

```sh
GOCACHE=/private/tmp/scriberr-go-cache make check test build
make test-recovery
python3 scripts/test_validation_metrics.py
python3 scripts/fetch-validation-corpus.py --output /private/tmp/scriberr-corpus
python3 scripts/validate-recordings.py --config config/homelab.example.json \
  --manifest /private/tmp/scriberr-corpus/manifest.json \
  --ids ami-ES2004b --models parakeet-tdt-vad nemotron-asr \
  --output /private/tmp/scriberr-recording-results.json
python3 scripts/validate-recordings.py --config config/homelab.example.json \
  --manifest /private/tmp/scriberr-corpus/manifest.json \
  --ids ami-ES2004b --models parakeet-tdt --offline-chunk-mode fixed \
  --output /private/tmp/scriberr-fixed-results.json
python3 scripts/validate-audio-path.py --config config/homelab.example.json \
  --audio /private/tmp/scriberr-corpus/ami-ES2004b.wav \
  --output /private/tmp/scriberr-audio-path.json
```

`validate-live-failures.py --help` describes the explicitly disruptive suite. It requires separate JSON argv commands for ordinary reconciliation restart and hard interruption, and can select scenarios. Supply commands only for the intended ASR service. It never guesses a restart target. A graceful restart alone may drain active work, so it cannot stand in for a hard process-loss test. Core CI runs only the deterministic local suite; no remote credentials, audio downloads or shared-server actions are part of CI.

`--monitor-ssh` is an optional homelab-specific read-only sampler for `llm-audiocpp-1` and `nvidia-smi`. Omit it for other deployments and measure their memory separately.

## Remaining limits and next diagnostic

- Quality is an open issue. Run a controlled NeMo/reference implementation comparison on the exact same PCM and transcript scoring before attributing omissions to Parakeet weights rather than audio.cpp/VAD/decoder behavior.
- Bit-exact attribution here covers this mono 16 kHz PCM16 recording. It does not establish that every stereo downmix, resampling case, damaged file or lossy codec is harmless. Existing tests cover format conversion and bounds; a new non-silent regression checks exact PCM preservation for already-normalized input.
- This is one long meeting, two clean clips per language and two distant-microphone excerpts, with no statistical confidence intervals. Multi-hour recordings, broad accents/languages, maximum word-count transactions, prolonged concurrent-client soak and repeated memory-growth testing remain unverified.
- Other clients still have independent access to audio.cpp. No cross-client ownership or exactly-once remote execution guarantee is claimed. Ambiguous remote failures require reconciliation before resuming.

## Final verification

Full Go race suite, vet, formatting and native build passed after the upload fix; the subsequent non-silent PCM regression and focused audio/adapter race tests passed. The deterministic subprocess suite passed again after the transport change. Python metric tests, script syntax and `git diff --check` passed. GitHub CI was updated but not run remotely. Final authenticated health was `ok`, version `v0.9.10-preview`, git `0e4a6bb`; Parakeet, Parakeet VAD, Nemotron and Silero VAD were all loaded. No Scriberr process or temporary test data directory is intentionally left running.


## Follow-up: timing diagnostics

Following this evaluation, new runs measure duration from the finalized prepared PCM WAV and persist out-of-bounds entry counts, maximum overrun and start regressions in run provenance. Transcript duration now uses that measured duration; the upstream estimate remains in provenance. Words and timestamps remain unchanged. This exposes the observed Nemotron tail issue to clients without claiming to repair alignment. Existing benchmark files and historical results retain their original values. Local regression coverage exercises incorrect engine duration, a 400 ms tail overrun, overlapping entries, preserved words and successful queue completion; no new live model evaluation was needed for this metadata change.
