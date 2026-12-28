# Scriberr · Core backend
Milestone 1 | Proposed design for a fresh installation | Companion migration [001_scriberr_core.sql](001_scriberr_core.sql)

## The unit of ownership

A recording belongs to one user. An upload creates one media record and one immutable original file. A user can download the original even if no transcription engine is installed. Renaming changes the display name. Two uploads of the same bytes are independent. There is no shared blob, reference count, or file replacement operation.

Scriberr's [current transcription model](https://github.com/rishikanthc/Scriberr/blob/main/internal/models/transcription.go) places AudioPath on TranscriptionJob. In this design, a later transcription run will reference media.id. A failed run, a second language, or a different model can all reuse the original. Do not create transcription tables in this milestone.

## Deployment and code boundaries

Run one Go process per data directory with the web UI and API on the same origin. Use an exclusive process lock on that directory before migration or recovery. Keep the SQLite database on local storage. Keep temporary and final files on the same filesystem. A deployment can mount a separate local media volume at data/objects. Allow only the service account to write there.

Use Go's net/http, database/sql, one maintained SQLite driver, embedded numbered SQL migrations and a small CLI. The [existing Go project](https://github.com/rishikanthc/Scriberr/blob/main/go.mod) uses Gin and GORM. Retaining Gin for an incremental rewrite only changes the HTTP package. Use explicit SQL for the new core so ownership checks and transactions are visible.

| Path | Responsibility |
| --- | --- |
| cmd/scriberr | serve, create-admin, configuration, dependency wiring, process lock and shutdown |
| internal/db | Open SQLite, configure connections, migrate, run short write transactions |
| internal/accounts | Users, passwords, sessions, admin rules and their SQL |
| internal/media | Ownership, metadata queries, upload, deletion and recovery |
| internal/media/files.go | Private local file operations and ID-to-path mapping |
| internal/httpapi | Routes, request limits, authentication, origin checks, JSON and streaming responses |

Use concrete structs. Each feature owns its SQL and returns domain errors. HTTP maps errors to response codes. Never serialize a database user or session directly. Start with files.go inside media. Extract a storage interface when a second implementation requires it. Keep HTTP headers, multipart parsing and response writers out of accounts and media.

Suggested service surface, with context as the first argument in actual Go code

~~~go
Upload(actor Actor, filename string, src io.Reader) (Media, error)
List(actor Actor, after Cursor, limit int) (Page, error)
Get(actor Actor, id string) (Media, error)
Rename(actor Actor, id, name string) (Media, error)
Open(actor Actor, id string) (Media, *os.File, error)
Delete(actor Actor, id string) error
~~~

The caller closes the file. Actor comes from validated credentials. The HTTP client has no owner_id field. Each service method uses actor.ID as a required SQL parameter. Admin privileges exist only in accounts. Keep recovery functions private to the server.

## Database operation

Use SQLite 3.38+ for the SQL features in the migration and ship a current patched release. Set journal_mode=WAL at startup and verify the result. Configure foreign_keys=ON, busy_timeout=5000 and synchronous=FULL on every connection using the driver configuration or connection hook. Test those settings after reconnecting. Start with one pooled connection per process. Keep result sets bounded and close rows before doing other work. Never acquire a second connection inside a transaction. Add read connections only if measuring contention warrants it.

Apply embedded migrations in numeric order. For each, BEGIN IMMEDIATE, execute the SQL, set PRAGMA user_version to the new integer, commit or roll back as a unit. Reject newer unknown versions. Refuse a nonempty unversioned database. Never run this initial migration over the existing Scriberr database. For an upgrade, write a separate importer that explicitly assigns legacy files to owners and verifies copied bytes before cutover. Preserve the old database and originals.

| Table | Invariant |
| --- | --- |
| users | Unique ASCII username ignoring case. Role and disabled status are independent. |
| sessions | The primary key is SHA-256 of a random token. Many sessions can belong to a user. |
| media | One owner, one immutable ID, one original. Only ready rows have to contain final byte count and detected type. |

Generate UUIDv4 IDs on the server. Validate canonical form before any file operation, including recovery from database rows. Never reuse IDs. Store timestamps as UTC Unix seconds. List in descending creation order with an ID tie-breaker. The first page omits the cursor predicate. Subsequent pages use the last returned pair. Fetch one extra row to decide whether to return next_cursor.

~~~sql
SELECT id, name, original_filename, content_type, size_bytes, created_at
FROM media
WHERE owner_id = ? AND state = 'ready'
  AND (created_at, id) < (?, ?)
ORDER BY created_at DESC, id DESC
LIMIT ?;

UPDATE media SET name = ?
WHERE id = ? AND owner_id = ? AND state = 'ready'
RETURNING id, name, original_filename, content_type, size_bytes, created_at;
~~~

Use the same id, owner_id and ready predicate for detail, download and transition to deleting. Zero matching rows means 404 for unknown, foreign and hidden media alike. UUID secrecy is never an authorization check.

## Users and access

1. Bootstrap with scriberr create-admin using a hidden password prompt or password from stdin. Run offline under the same directory lock. Only allow initial creation when the users table is empty. Never expose a first-visitor signup endpoint.
2. Admins create accounts, change usernames or roles, disable or re-enable users and reset passwords. Allow users to change their own password after verifying their current password. No public registration. Disable retains files. Omit permanent account deletion until data disposition is explicit.
3. Hash passwords with an established Argon2id implementation, fresh random salt and encoded parameters. Start at 19 MiB, two iterations and parallelism one or stronger after measuring. Bound concurrent hashes, throttle login attempts and return generic login failures. Perform hashing outside write transactions.
4. For login, generate 32 random bytes, base64url encode for the cookie and store only the SHA-256 digest of the raw bytes. Insert the session only if the user is still active and the verified hash still matches. Use a fixed seven-day expiry initially. Use a host-only HttpOnly SameSite=Lax cookie with Path=/ and Secure over HTTPS. Require HTTPS outside explicit loopback development. Reject cross-origin browser writes including login using a configured exact origin and require a custom request header on writes. Keep credentialed cross-origin access off.
5. Join sessions to users on every request and check expiry and disabled_at. Logout removes that session. Remove expired sessions at startup and periodically. Delete all affected sessions on password reset, password change, disable or role change in the same transaction. Disabling blocks new requests. Streams already authorized may finish.
6. Use BEGIN IMMEDIATE for admin mutations. Recheck the acting admin's active role inside the transaction. Refuse any operation that would leave zero active admins. Two concurrent demotions must never succeed together. Recheck active ownership before publishing a long upload.

## Files and failure handling

For media ID 8ab… use data/objects/8a/8ab… with the full canonical ID as basename. Use a sibling 8ab….part while writing. The directory prefix is the first two hex characters. Changing a title, username or data root leaves the key unchanged. No path column is needed. Keep all objects outside the web root. Use private permissions, rooted file operations and exclusive temporary creation. Never accept a path, URL or object key from the client.

### Upload

1. Authenticate and check origin before reading the body. Require a single file part. Use MaxBytesReader with bounded multipart overhead and MultipartReader for streaming. Enforce a separate file byte limit by reading up to limit + 1. Reject empty, oversized, malformed and extra parts before publication. Limit concurrent uploads and configure a disk reserve. Return 507 on insufficient local capacity.
2. Sanitize the original basename, rejecting control characters, path separators and invalid UTF-8. Default the editable name to the basename. Insert an uploading row in a short statement before creating any file. This records recovery intent.
3. Stream to the temporary file with a bounded buffer, counting actual bytes. Accept an explicit allowlist such as WAV, MP3, FLAC, Ogg, MP4/M4A and WebM. Check container signatures against the extension. Ignore the client MIME claim. Use a tested container detector for formats the standard sniffer misses. M1 promises storage of recognized containers. A video may lack a usable audio track. Verify decodability when transcription is introduced.
4. Sync and close the file. Rename within its directory to the final key, refusing to overwrite an existing object. Sync directory entries for durability on supported filesystems, including a newly created shard's parent. Then update the row from uploading to ready with byte count and detected type, conditioned on the owner still being active. Require exactly one changed row. Return 201 only after commit.
5. On failure, clean up the incomplete files and then the uploading row. If the publication commit outcome is uncertain, reread state first. Never remove a ready file. If the database is unavailable, leave recovery to startup. A lost HTTP response after commit may leave a valid upload. Refresh the list before retrying. No idempotency protocol in M1.

### Read, rename and delete

- Open only after the owner-scoped query. Stream the handle with http.ServeContent for seeking and byte ranges. Use a safe attachment filename derived from the edited name and the original validated extension, mime.FormatMediaType, nosniff and Cache-Control private, no-store. Never expose storage paths or mount a static file server. Rename only updates name. Allow duplicate display names.
- Delete first commits a conditional change from ready to deleting. The item immediately disappears from reads. Remove the object, treating an absent file as success, then delete the deleting row. Return 204 on completion. If cleanup fails, retain the hidden row and return 202. Retry deleting rows periodically in small batches. An already-open stream may finish. Never reuse the key.
- Before accepting traffic, recover uploading rows by deleting both temporary and final files, then the row. Resume deleting rows the same way. If removal fails, retain the row and log the ID for retry. Only clean uploading rows during exclusive startup or from the upload handler that owns them. A periodic sweep could destroy a live transfer.
- A ready row with missing bytes indicates a storage fault. Return 503 to its owner, log the ID and preserve metadata for repair. On an open failure, recheck visibility first to handle concurrent deletion. Never silently wipe metadata or unrelated files during recovery.

## HTTP contract

Prefix all routes with /api/v1. Use JSON except for multipart upload and binary download. Reject unexpected JSON fields. Use a stable error envelope with a machine-readable code and safe message. Omit credentials, internal states and disk paths from responses.

| Method and path | Result |
| --- | --- |
| POST /session | Username and password → 200 with current user and cookie |
| GET /session | Current user or 401 |
| DELETE /session | Revoke current session and clear cookie, 204 |
| PUT /me/password | Current and new passwords, 204, sign in again |
| GET /admin/users | Paginated user list, including disabled accounts |
| POST /admin/users | Username, initial password and optional role, 201 |
| PATCH /admin/users/{id} | Change username, role or disabled flag, 200 |
| PUT /admin/users/{id}/password | Set new password and revoke sessions, 204 |
| POST /media | Single multipart field file, 201 with metadata and Location |
| GET /media | items and next_cursor, default 50, maximum 100 |
| GET /media/{id} | Owned metadata, 200 |
| PATCH /media/{id} | Only name, trimmed to 1–255 characters, 200 |
| GET or HEAD /media/{id}/content | Original bytes or headers, 200 or 206 for a valid partial GET |
| DELETE /media/{id} | 204 removed or 202 pending cleanup |

Use 400 for malformed input, 401 for no active session, 403 for non-admin access to admin routes, 404 for inaccessible media, 409 for duplicate usernames or last-admin conflicts, 413 for size limits and 415 for unsupported formats.

## Implementation order and acceptance tests

1. Boot and identity. Migrate an empty database, restart twice, bootstrap an admin, create two users and log in. Test case-insensitive duplicates, simultaneous demotions, expiry, logout, password changes and immediate session revocation.
2. Library. Upload and list recordings. With a real temporary filesystem and SQLite database, attempt every media operation as the owner, another user and an unrelated admin. Verify the latter two cannot access or mutate the file. Test identical filenames, renamed downloads, seeking, cursor ties and a large upload while another user logs in.
3. Recovery. Kill the process during streaming, after rename, after ready commit, after marking deletion and after unlink. Restart twice. Only committed ready files should remain visible. Inject disk-full, permission and missing-file failures. Confirm memory use stays bounded and no SQL transaction spans file transfer.
4. Operations. Stop the service, back up the entire data directory including the SQLite side files and objects together, restore to a fresh path and compare downloaded bytes. Document the single-process constraint.

## Boundary for the next milestone

Add a transcription run referencing media.id when ASR arrives. A dedicated audio.cpp adapter can call its server API or CLI. Keep model installation, runtime selection and engine details out of accounts, media and upload handlers. Decide how active runs interact with deletion at that point. Defer a separate queue, shared libraries, deduplication, object-store drivers, per-model tables and generalized permission systems until a concrete use case requires them.

## References

- [SQLite WAL and concurrency](https://sqlite.org/wal.html)
- [OWASP file upload guidance](https://cheatsheetseries.owasp.org/cheatsheets/File_Upload_Cheat_Sheet.html)
- [OWASP password storage](https://cheatsheetseries.owasp.org/cheatsheets/Password_Storage_Cheat_Sheet.html) and [session management](https://cheatsheetseries.owasp.org/cheatsheets/Session_Management_Cheat_Sheet.html)
- [audio.cpp](https://github.com/0xShug0/audio.cpp)
