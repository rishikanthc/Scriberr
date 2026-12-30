# Core HTTP API

All paths below start with `/api/v1`. JSON requests require `Content-Type: application/json`; unexpected fields, non-object bodies and trailing JSON are rejected. All writes require `X-Scriberr-Request: 1`. Browser writes must originate from the configured exact `--origin`. Authentication uses the host-only, HttpOnly, SameSite=Lax `scriberr_session` cookie, Secure in production. GET/HEAD requests do not require the custom header.

| Method | Path | Body / result |
| --- | --- | --- |
| POST | `/session` | `{username,password}` → 200 user and session cookie |
| GET | `/session` | 200 current user |
| DELETE | `/session` | 204, revoke this session and clear cookie |
| PUT | `/me/password` | `{current_password,new_password}` → 204, revoke all own sessions |
| GET | `/admin/users?limit=50&cursor=...` | 200 `{items,next_cursor}`; cursor is the last username, case-insensitive ascending order |
| POST | `/admin/users` | `{username,password,role?}` → 201 user; role defaults to `user` |
| PATCH | `/admin/users/{id}` | `{username?,role?,disabled?}` → 200 user |
| PUT | `/admin/users/{id}/password` | `{password}` → 204; revoke affected sessions |
| POST | `/media` | One multipart field `file` → 201 metadata and Location |
| GET | `/media?limit=50&cursor=...` | 200 `{items,next_cursor?}`; opaque cursor, newest first with ID tie-breaker |
| GET | `/media/{id}` | 200 metadata |
| PATCH | `/media/{id}` | `{name}` → 200 metadata |
| DELETE | `/media/{id}` | 204 deleted or 202 `{status:"cleanup_pending"}` |
| GET / HEAD | `/media/{id}/content` | Original file, attachment filename based on edited name and original extension; ranges supported |

Page size defaults to 50, maximum 100. Pass returned cursors unchanged (URL-encoded). An absent or empty next cursor means the end. Concurrent username edits can move rows between admin-list pages.

User responses contain only `id`, `username`, `role`, `disabled_at` (Unix seconds or null), and `created_at`. Media responses contain only `id`, `name`, `original_filename`, `content_type`, `size_bytes`, and `created_at`. Timestamps use UTC Unix seconds. Media state, owner IDs, disk paths, password hashes and session hashes are never returned.

Usernames are 1–64 ASCII letters, digits, dots, underscores or hyphens, unique ignoring case. Passwords are 12–1024 bytes. Names are trimmed to 1–255 Unicode characters; path separators, control characters and invalid UTF-8 are rejected. Original filenames must already be basenames. Disabling retains recordings. Password changes, resets, disabling and role changes revoke all affected sessions. The last active admin cannot be disabled or demoted.

Errors use `{"error":{"code":"not_found","message":"Not Found"}}`. Codes include `invalid_input` / `invalid_json` (400), `unauthorized` (401), `forbidden` / `origin_rejected` (403), `not_found` (404), `conflict` (409), `too_large` (413), `unsupported_media` (415), `rate_limited` (429), `internal_error` (500), `storage_unavailable` / `busy` (503), and `insufficient_storage` (507). Unknown, hidden and foreign media all return 404. Error responses omit internal filesystem and database details.

An upload is published only after the full multipart stream is validated and bytes are durable, with the owner still active. A lost response after publication can leave a valid item: refresh the library before retrying. Uploads are not idempotent. Existing authorized streams can complete after an account is disabled or a recording is deleted.

## Transcription development milestone

The complete machine-readable development contract is [openapi.json](../internal/httpapi/openapi.json), also served at `GET /api/v1/openapi.json`. Regenerate it with `python3 scripts/generate-openapi.py` when changing schemas. The existing account/media rules above also apply to transcription resources: users can access only their own content, including when the caller is an administrator.

- `/api/v1/transcription-models`: sanitized configured model capabilities and observed availability.
- `/api/v1/transcription-profiles`: private CRUD; updates supply the full profile fields and expected revision. A default profile cannot be deleted until preferences are changed.
- `/api/v1/me/preferences`: automatic transcription enabled flag and default profile.
- `/api/v1/media/{id}/transcriptions`: list or enqueue runs with a profile ID. Creation and retry accept `Idempotency-Key` (24-hour retention).
- `/api/v1/transcriptions/{id}`: run status; subresources `cancel`, `retry`, `transcript`, and paginated `words`.
- `/api/v1/admin/inference`: runtime status; `dispatch` pauses/resumes; `models/{id}/load` and `models/{id}/unload` start asynchronous operations; `operations/{id}` reports completion. Unsupported explicit loading returns 501.
- `/health/live` and `/health/ready`: process and core storage readiness. ASR downtime does not make the media library unready.

Upload query parameters: `transcription=default` (default), `transcription=skip`, or `transcription=profile&profile_id=<id>`. The upload response optionally includes `transcription_run_id`. Snapshot selection precedes streaming; publishing the ready recording and automatic run is transactional. When queue capacity is exhausted, the recording is retained with a failed automatic run.

Runtime dispatch returns 204. Resuming uncertain work requires `acknowledge_uncertain: true` after an administrator has reconciled remote activity. This acknowledgment cannot cancel or verify remote work. See [the audio.cpp contract](AudioCpp-Contract.md) before exercising shared-server control operations.


### Transcript timing diagnostics

For newly completed runs, transcript `duration_ms` is measured from the prepared mono 16 kHz PCM audio (rounded up to the next millisecond). It is independent of the engine's duration estimate. Run `provenance` includes `input_duration_ms`, the original nullable `upstream_duration_ms`, and `timing_quality`:

- `entries_beyond_audio`: returned word/fragment entries whose start or end exceeds the measured duration, with no additional tolerance.
- `max_overrun_ms`: largest excess beyond that duration, or zero.
- `start_regressions`: adjacent entries whose start time decreases. Overlapping speech can cause this; it is diagnostic, not necessarily an error.

Scriberr preserves transcript text and normalized upstream word timestamps, including overruns. These diagnostics do not fail a completed transcription or pause dispatch. Clients should bound playback seeks and export intervals to `[0, duration_ms]`; an entry wholly outside the recording has no usable audio interval. A zero count does not establish alignment accuracy. Older persisted runs are unchanged and may lack this metadata or contain upstream duration estimates.
