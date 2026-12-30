# Backend milestone implementation status

Development work on `core-rebuild`, 2026-12-29. No Scriberr release, registry publication, Git push, or Git tag is part of this work. Homebrew and release automation are deferred.

## Implemented

- Private, revisioned transcription profiles and per-user automatic upload preferences; each run stores an immutable admission snapshot.
- Transactional publication of media and automatic runs. Queue pressure preserves the original and creates a failed automatic run; manual queue pressure returns 429.
- Durable FIFO queue, one active Scriberr run, bounded preparation/inference, explicit idempotent retry, cancellation, expiry, account-disable handling and startup recovery.
- FFmpeg derivatives (conversion tested for WAV, MP3, FLAC, Ogg/Opus, M4A and WebM) in private temporary directories, fixed argument construction, restricted inputs/protocols, output and disk bounds, deadlines, cleanup and unchanged original bytes.
- audio.cpp offline/SSE adapter, configured model allowlist, validated options and normalized timestamps. Runtime operations are admin-only and serialized with Scriberr inference.
- Durable uncertainty quarantine on interrupted/ambiguous remote work. Operator acknowledgment is required after external reconciliation; local cancellation alone does not prove remote work stopped.
- Prepared-audio duration measurement and persisted timing diagnostics for out-of-bounds and nonmonotonic word timestamps; original upstream timing remains available without silent clamping.
- Ownership enforcement on all content, result persistence guarded by execution token and active account, cursor pagination, health routes, request IDs, redacted errors and structured diagnostics.
- Additive SQLite migration, startup wiring, configuration precedence, orderly shutdown, checked-in OpenAPI with response-shape and local-reference checks, local Docker packaging and CI checks.

## Evidence

| Area | Validation |
| --- | --- |
| Core regression | Existing account, session, private media, range, filesystem and subprocess crash tests pass |
| Migration | Upgrade preserves original core data; schema constraints and triggers exercised |
| Profiles and upload | Ownership, snapshot immutability, default settings, publication rollback, quota exhaustion and offline queue tests |
| Worker | Fake runtime success/failure/cancellation, late-success exclusion, restart recovery, explicit retries and concurrent idempotency tests |
| Runtime coordination | Serialization, authorization, uncertainty recovery and explicit stale-in-flight acknowledgment tests |
| Transport | Multipart construction, SSE completion/error handling, bounds, timestamp normalization, redirects, credentials, gateway-timeout quarantine and selected unload tests |
| Live v0.9.9 | Authenticated discovery plus real upload-to-transcript, byte-preserving download and restart persistence for Parakeet, Parakeet VAD and streaming Nemotron using synthetic silence |
| Live preview | Speech, controlled noise, distant-microphone and full-meeting tests; exact waveform/result attribution; live interrupted SSE recovery, cancellation, Scriberr process loss and concurrent external load/unload passed their integrity checks. Quality and upstream Nemotron tail timestamps remain open issues; new runs now expose measured duration and timing diagnostics while preserving upstream words. See the dedicated report for metrics and scope. All initial models were restored. |
| Docker | Linux development image build, bundled FFmpeg, nonroot startup/readiness and graceful stop passed in a temporary isolated container |
| Local tooling | `make check test build` passed: gofmt, vet, race suite and native static build; Linux amd64/arm64 and macOS amd64 cross-builds passed |

The architectural acceptance matrix is a target, not a blanket assertion that every fault-injection scenario passed. The new deterministic subprocess suite kills Scriberr during active HTTP inference and exercises shutdown, cancellation, upstream disconnect and queue pressure. It does not kill a process at every remote/control boundary. The existing core includes subprocess crash tests for file publication. Live evidence and limitations are recorded in [the validation report](Validation-2026-12-29.md).

## Remaining validation and limitations

- The homelab now runs pinned audio.cpp v0.9.10-preview (`0e4a6bba947490b0637ea70296db5a4ac474db5a`) with native management, `ui_management: true`, and `models_root: /models`. The old image/configuration are retained. This preview is a development checkpoint, not the latest stable release.
- Scriberr's Docker image was built on the homelab host and passed FFmpeg presence, UID 10001, isolated startup/readiness and graceful-stop checks. No application port or registry image was published. GitHub CI itself has not been run for these unpushed changes.
- Speech validation now includes English/French/German clips, controlled noise, real distant-microphone excerpts and a 39-minute AMI meeting. It exposed and fixed large multipart-upload interoperability; direct full-context Parakeet also demonstrated a GPU workspace limit. The quality issue is reproduced upstream with byte-identical audio, excluding Scriberr preprocessing/result handling for that recording. See [the validation report](Validation-2026-12-29.md). Broad corpus evaluation, a full GPU OOM matrix and sustained multi-client soak remain untested.
- No cross-client lock is claimed. Other clients can use or mutate audio.cpp independently. There is no automatic idle unload, model installation, server restart API, or arbitrary runtime configuration endpoint in Scriberr.
- The bounded result write is one SQLite transaction (up to 100,000 word entries). It has not been benchmarked at the maximum size; measure writer latency before expanding limits.
- One local application process/data directory is supported. SQLite/object backups require a consistent stopped snapshot; no legacy import or horizontal scheduler is included.

## Review and test commands

```sh
GOCACHE=/private/tmp/scriberr-go-cache make check test build
python3 scripts/generate-openapi.py
git diff --check
```

Use a new temporary data directory for integration experiments. Keep API credentials in environment/secret files. For shared-server tests, preserve registrations and restore original residency after deliberate lifecycle actions. Verify engine version, all expected model IDs, service health and a real inference after deployment changes.

For an opt-in live smoke test, supply the normal ASR credential and run:

```sh
python3 scripts/smoke-inference.py --config config/homelab.example.json
```

The script creates and removes a temporary data directory, runs a temporary loopback server, uses synthetic silence, and checks automatic transcription, original bytes, and persistence across a graceful restart. `--exercise-model-control` additionally unloads/reloads the selected shared model and checks its residency; use that flag only when shared-model mutation is intended. It does not test speech accuracy.

## Speech and recovery validation tooling

`make test-recovery` runs isolated subprocess fault tests. `scripts/fetch-validation-corpus.py`, `scripts/validate-recordings.py`, `scripts/validate-audio-path.py`, and the explicitly disruptive `scripts/validate-live-failures.py` support repeatable opt-in evaluation. Core CI includes the deterministic recovery suite only. The numeric evidence and corpus hashes are under `docs/validation/2026-12-29/`; audio and full transcripts are not checked into the repository.
