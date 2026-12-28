# Scriberr core

A fresh Go backend for a private media library. Recordings exist independently of transcription. This branch implements accounts, server-side sessions, immutable original uploads, private libraries, ranged downloads and crash recovery. It has no web UI or transcription engine yet.

The previous application remains in `main` and Git history. This rebuild started from `a353078fd96b8aca4002681813524b7397c90df1` on `codex/core-rebuild`. **Use a new data directory. There is no legacy importer yet.**

## Run locally

Requires Go 1.26 or later on Linux or macOS. SQLite is embedded through the pure-Go modernc driver; no database service, Python, Node, FFmpeg or ASR runtime is required.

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
  objects/
    8a/
      8ab731dc-b038-4e17-91da-32afcb574910
```

Run one process per local data directory. An exclusive OS lock is acquired before any database migration or recovery, including for offline CLI operations. The data directory and object volume must be writable only by the service account. Network filesystems and Windows are not supported in this milestone.

Defaults: 1 GiB maximum per file, two simultaneous uploads, 256 MiB disk reserve, seven-day sessions, ten login attempts per direct peer per minute, two simultaneous Argon2id hashes. Configure `--max-upload-bytes` and `--disk-reserve-bytes` as needed. Capacity admission conservatively reserves the full maximum for each active upload. Uploads have a 30-minute request read deadline.

Uploads recognize WAV, MP3, FLAC, Ogg/Opus, MP4/M4A/M4B and WebM signatures and require a matching extension. Client MIME types are ignored. This verifies recognized container signatures, not full decodability or the presence of an audio track. Downloads preserve original bytes and support HTTP ranges. Admins cannot access other users' recordings.

Startup removes interrupted uploads and resumes deletions before accepting requests. Failed deletions remain hidden and retry every minute. Ready metadata is retained when bytes are missing or inconsistent, and its owner receives 503. File publication uses an atomic, non-overwriting sibling hard link followed by removal of the temporary name, plus file/directory syncs. This has the same publication boundary as rename while refusing to overwrite an existing object; local storage must support hard links and directory sync.

## Build, test and deploy

```sh
make check test build
# Container build; put an HTTPS reverse proxy in front of the service.
docker build -t scriberr-core .
docker volume create scriberr-core-data
docker run --rm -it -v scriberr-core-data:/data scriberr-core \
  create-admin --data-dir /data --username admin
docker run --rm -p 127.0.0.1:8080:8080 -v scriberr-core-data:/data scriberr-core \
  serve --data-dir /data --listen 0.0.0.0:8080 --origin https://scriberr.example.com
```

The container runs as UID/GID 10001. Bind mounts must be owned by that account. Tests use real SQLite databases and files, and subprocesses exit at durable crash boundaries. CI runs formatting, vet, race tests and a static build on Linux and macOS.

To back up, stop the server and copy the **entire data directory**, including any WAL/SHM files and objects, as one consistent snapshot. If `objects` is a separate mount, include that volume. Restore to a fresh local path, retain private ownership/permissions, then start against it. Never restore a database independently of its objects or run recovery on an actively used directory.

See [API contract](docs/API.md), the supplied [design](docs/Scriberr-Core.md), and the [initial migration](internal/db/migrations/001_core.sql). Future work: a web UI, a legacy importer, and transcription runs backed by an audio.cpp adapter.
