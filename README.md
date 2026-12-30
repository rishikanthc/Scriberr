# Scriberr core

A fresh Go backend for a private media library. Recordings exist independently of transcription. This development branch implements accounts, server-side sessions, immutable uploads, private libraries, transcription profiles, optional automatic transcription, durable runs, and an audio.cpp adapter. It has no web UI yet. Nothing in this milestone is a release.

The previous application remains in `main` and Git history. This rebuild started from `a353078fd96b8aca4002681813524b7397c90df1` on `core-rebuild`. **Use a new data directory. There is no legacy importer yet.**

## Run locally

Requires Go 1.26 or later on Linux or macOS. SQLite is embedded through the pure-Go modernc driver; no database service is required. FFmpeg must be installed to start the server. Transcription additionally needs an independently managed audio.cpp server; the library remains usable when it is offline.

```sh
make build
./bin/scriberr create-admin --data-dir ./data --username admin
./bin/scriberr serve --data-dir ./data --dev --origin http://127.0.0.1:8080
```

`create-admin` prompts without echoing the password. For automation, supply a secret through stdin with `--password-stdin`. Passwords must be 12–1024 bytes. Bootstrap works only with an empty users table, while the server is stopped.

Example API session (the login command reads the password interactively through curl's request data input; replace the placeholder in the input):

```sh
curl -c /tmp/scriberr.cookies \
  -H 'X-Scriberr-Request: 1' -H 'Content-Type: application/json' \
  --data-binary @- http://127.0.0.1:8080/api/v1/session
# Enter {"username":"admin","password":"YOUR_PASSWORD"}, then EOF.

curl -b /tmp/scriberr.cookies -H 'X-Scriberr-Request: 1' \
  -F 'file=@recording.wav' http://127.0.0.1:8080/api/v1/media
curl -b /tmp/scriberr.cookies http://127.0.0.1:8080/api/v1/media
```

The service listens on loopback by default. In production, terminate HTTPS at a reverse proxy and set `--origin https://your-scriberr-host`. Keep the HTTP listener private. HTTP cookies without `Secure` are allowed only with explicit `--dev`, a loopback origin and a loopback listener. Every write, including login, requires `X-Scriberr-Request: 1`. Browser writes must have the configured exact origin. CORS is not enabled. The proxy should preserve `Origin` and allow uploads up to the configured limit. Login throttling uses the direct peer address and deliberately does not trust forwarded headers; behind a proxy the throttle is shared.

## Data and limits

```text
data/
  .scriberr.lock
  scriberr.db          # WAL/SHM side files may also exist
  work/                # temporary prepared audio, cleaned on startup
  objects/
    8a/
      8ab731dc-b038-4e17-91da-32afcb574910
```

Run one process per local data directory. An exclusive OS lock is acquired before any database migration or recovery, including for offline CLI operations. The data directory and object volume must be writable only by the service account. Network filesystems and Windows are not supported in this milestone.

Defaults: 1 GiB maximum per file, two simultaneous uploads, 256 MiB disk reserve, seven-day sessions, ten login attempts per direct peer per minute, two simultaneous Argon2id hashes. Configure `--max-upload-bytes` and `--disk-reserve-bytes` as needed. Capacity admission conservatively reserves the full maximum for each active upload. Uploads have a 30-minute request read deadline.

Uploads recognize WAV, MP3, FLAC, Ogg/Opus, MP4/M4A/M4B and WebM signatures and require a matching extension. Client MIME types are ignored. This verifies recognized container signatures, not full decodability or the presence of an audio track. Downloads preserve original bytes and support HTTP ranges. Admins cannot access other users' recordings.

Startup removes interrupted uploads and resumes deletions before accepting requests. Failed deletions remain hidden and retry every minute. Ready metadata is retained when bytes are missing or inconsistent, and its owner receives 503. File publication uses an atomic, non-overwriting sibling hard link followed by removal of the temporary name, plus file/directory syncs. This has the same publication boundary as rename while refusing to overwrite an existing object; local storage must support hard links and directory sync.

## Local builds and tests

```sh
make check test build
# Local container build; this does not publish an image.
docker build -t scriberr-core .
docker volume create scriberr-core-data
docker run --rm -it -v scriberr-core-data:/data scriberr-core \
  create-admin --data-dir /data --username admin
docker run --rm -p 127.0.0.1:8080:8080 -v scriberr-core-data:/data scriberr-core \
  serve --data-dir /data --listen 0.0.0.0:8080 --origin https://scriberr.example.com
```

The container runs as UID/GID 10001. Bind mounts must be owned by that account. Tests use real SQLite databases and files, and subprocesses exit at durable crash boundaries. CI runs formatting, vet, race tests and a static build on Linux and macOS.

To back up, stop the server and copy the **entire data directory**, including any WAL/SHM files and objects, as one consistent snapshot. If `objects` is a separate mount, include that volume. Restore to a fresh local path, retain private ownership/permissions, then start against it. Never restore a database independently of its objects or run recovery on an actively used directory.

See [API contract](docs/API.md), the supplied [design](docs/Scriberr-Core.md), and the [initial migration](internal/db/migrations/001_core.sql). Future work includes a web UI and a legacy importer.

See the [architecture](docs/Backend-Architecture.md), [implementation status and validation limits](docs/Implementation-Status.md), and [verified audio.cpp contract](docs/AudioCpp-Contract.md). Docker is development packaging only. Homebrew packaging and release automation are deferred.

## Transcription configuration

Configuration precedence is defaults, `--config` JSON, `SCRIBERR_*` environment variables, then explicit command-line flags. Use [the general example](config/scriberr.example.json) or [the homelab example](config/homelab.example.json) as a starting point. Set the data directory and origin for your environment. Supply the upstream credential through `SCRIBERR_ASR_API_KEY` or `--asr-key-file`; a configured key file takes precedence. Never commit credentials.

```sh
./bin/scriberr serve --config config/homelab.example.json
```

The configured model catalog is an allowlist. Profiles reference those exact model IDs; different sizes require separately provisioned upstream model IDs. Currently supported families are Parakeet TDT and Nemotron ASR. Preparation converts recognized uploads to mono 16 kHz PCM WAV in private, bounded temporary storage. Original bytes remain unchanged.

Create private profiles through `/api/v1/transcription-profiles`, then configure `/api/v1/me/preferences`. Automatic transcription starts disabled. Uploads accept `transcription=default`, `transcription=skip`, or `transcription=profile&profile_id=...`. The profile is snapshotted at admission. A full queue preserves the uploaded recording and records a failed automatic run. Manual requests return 429 when full.

Scriberr runs one inference at a time, uses explicit retries, and never automatically evicts shared models. Admin APIs provide dispatch pause/resume and asynchronous load/unload operations. Explicit load requires upstream management support plus a complete operator-supplied registration. Configured upstream models can reload on inference. Network ambiguity or interruption during remote work quarantines dispatch: an administrator must reconcile upstream activity and explicitly acknowledge uncertainty before resuming. Local cancellation does not prove remote GPU work stopped.

Defaults are 20 pending runs per user, 100 globally, 24-hour queue expiry, 10-minute preparation and 30-minute inference deadlines, and 512 MiB maximum prepared audio. JSON settings and corresponding command-line flags configure these limits. Gateway timeouts must accommodate the chosen workload; the current homelab gateway has a shorter response-header deadline.

### Speech and failure validation

See [the validation report](docs/Validation-2026-12-29.md) for measured multilingual, noisy and long-meeting results, audio-path attribution, and recovery checks. `make test-recovery` runs the deterministic subprocess suite without a shared ASR service. Live evaluation scripts are opt-in; disruptive tests require explicit service restart commands.
