# Scriberr backend architecture and implementation specification

Status: **Development specification — implementation and validation tracked separately**  
Date: 2026-12-29  
Branch: `core-rebuild`  
Scope: application foundations, transcription profiles, automatic transcription, durable runs, and shared inference-runtime management.

This document extends [Scriberr Core](Scriberr-Core.md). The [API contract](API.md) and checked-in OpenAPI describe implemented endpoints. This document retains design rationale and target acceptance criteria; consult [implementation status](Implementation-Status.md) for what has actually been tested and [audio.cpp contract](AudioCpp-Contract.md) for verified capabilities and remaining gaps.

## 1. Requirements and decision status

### Agreed requirements

- Scriberr is a private, multi-user media library with transcription capabilities.
- Retain Go, SQLite, local original files, a single application process, and feature-oriented packages.
- Original recordings have a lifecycle independent of transcription.
- Users can save multiple transcription profiles, including profiles selecting different models or model sizes when those models are available.
- Automatic transcription on upload is configurable and uses a saved profile.
- Scriberr must support controlling audio.cpp model lifecycle and supported runtime operations through APIs.
- audio.cpp is shared: other clients may transcribe, load and unload models. Scriberr must also be able to load and unload through supported APIs; it does not have exclusive control.
- Draft and discuss the design before implementing this milestone.

### Defaults selected for this development milestone

| Decision | Default | Reason |
| --- | --- | --- |
| Profile ownership | Private to a user | Matches private media libraries |
| Automation settings | Per user, disabled initially | Avoids unexpected inference on upload |
| Runs per automatic upload | One selected profile | Predictable cost and behavior |
| Scheduler concurrency | One active Scriberr run | Bounds Scriberr work; other clients can still execute concurrently |
| Model residency | Reuse available models; load required models without automatically evicting others | Other clients may rely on existing residency |
| Queue ordering | FIFO by creation time and ID | Simple and avoids starvation caused by model affinity |
| Automatic retry | Disabled initially | Avoids repeating inference after uncertain network outcomes |
| Retry action | New run linked to the prior run | Preserves immutable execution history |
| Delete media with nonterminal runs | Reject with 409 until work is cancelled or finishes | Avoids deleting input needed by a worker |
| Idle unload | Disabled by default; opt-in only with verified server-side coordination | Local idleness does not prove a shared model is unused |
| Installation of weights | Provision externally in the first slice | Installation is a separate capability from loading |
| Live transcription | Later milestone | First establish durable processing of stored recordings |

The audio.cpp instance and its GPU capacity are shared resources. A model loaded by Scriberr can subsequently be used by another client; recording who initiated a load does not establish ownership. The homelab also runs other GPU workloads, so capacity cannot be inferred from Scriberr’s queue alone.

## 2. Goals, boundaries, and invariants

The first end-to-end outcome is: upload a recording, optionally queue a profile automatically, observe preparation and inference, and retrieve a durable transcript with supported word timestamps.

Invariants:

1. Every media, profile, run, and result request is authorized against its owner. Being an administrator does not grant access to another user's recordings or transcripts.
2. Original bytes are immutable. Preparation creates temporary derivatives, never overwrites an original.
3. A run contains an immutable snapshot of its requested profile configuration.
4. A ready upload and its intended automatic run are published in one SQLite transaction.
5. No transaction spans upload, decoding, model loading, inference, or network I/O.
6. One runtime manager serializes Scriberr-originated model operations and inference admission. It cannot serialize operations issued by other clients.
7. A terminal run never changes back to running. A retry has a new ID.
8. Cancellation and completion use conditional updates so that a late result cannot overwrite cancellation.
9. Unknown upstream execution state is treated as unknown, not as proof that execution stopped.
10. A runtime outage does not take down login, media upload, listing, or download.
11. Public model responses and user profiles contain no commands, upstream URLs or filesystem paths. Private operator configuration may contain complete model registrations and server-local paths.
12. A startup lock protects the Scriberr data directory only. Safe shared-server coordination requires an upstream atomic guard, lease or equivalent protocol honored by all relevant callers; a local mutex is insufficient.

Out of scope initially: shared libraries, generalized RBAC, Redis, separate worker services, multi-instance Scriberr, model installation marketplaces, automatic GPU placement, live PCM streaming, transcript editing, summaries, and a legacy importer.

## 3. Architecture

```mermaid
flowchart TD
    Client[Web UI or API client] --> HTTP[HTTP API]
    HTTP --> Accounts[Accounts]
    HTTP --> Library[Library application service]
    HTTP --> Profiles[Transcription profiles]
    HTTP --> Runs[Transcription service]
    HTTP --> Admin[Runtime administration]
    Library --> Media[Media and original storage]
    Library --> Plans[Resolve and snapshot transcription plan]
    Profiles --> Plans
    Library --> DB[(SQLite)]
    Accounts --> DB
    Profiles --> DB
    Runs --> DB
    Worker[In-process worker] --> DB
    Worker --> Media
    Worker --> Prepare[Audio preparation]
    Worker --> Runtime[Runtime manager]
    Admin --> Runtime
    Runtime --> Adapter[audio.cpp adapter]
    Adapter --> Gateway[Configured inference or control endpoint]
    Gateway --> Engine[audio.cpp instance]
    Media --> Originals[(Immutable original files)]
    Prepare --> Temporary[(Temporary run files)]
```

The inference and control endpoints may differ. The diagram expresses responsibilities, not a claim that llama-swap currently forwards all management APIs.

### Package ownership and dependency rules

| Package | Owns | Must not own |
| --- | --- | --- |
| `cmd/scriberr` | CLI parsing and bootstrap entry points | Feature SQL or HTTP handlers |
| `internal/app` | Construction, startup order, shutdown, worker lifetime | Generic service-locator abstractions |
| `internal/config` | Typed settings, validation, secret references | User profile data |
| `internal/db` | Connection setup, migrations, transaction helper | A generic repository abstraction |
| `internal/accounts` | Users, credentials, sessions, administration | Transcription options |
| `internal/media` | Metadata, owner-scoped file access, upload staging and deletion | Upstream model APIs |
| `internal/profiles` | Profiles, revisions, automation preferences, plan resolution | Live model loading |
| `internal/library` | Upload orchestration and atomic media/run publication | Duplicate media or transcription SQL |
| `internal/transcription` | Runs, queue claims, result persistence, cancellation and retries | Vendor HTTP response types |
| `internal/audio` | Bounded conversion and derivative validation | Original-file mutation |
| `internal/inference` | Runtime state, residency policy, serialized control operations | Public HTTP handlers |
| `internal/audiocpp` | Transport, authentication, upstream schemas and capability mapping | Application ownership decisions |
| `internal/httpapi` | Public contracts, authentication, validation and error mapping | Background workflow execution |

Use concrete structs by default. Define a small inference interface where the transcription/runtime code needs deterministic fake-server tests. Do not create a broad provider/plugin framework.

For cross-feature transactions, feature packages expose narrow transaction-aware operations. `library` coordinates those operations using one transaction; it does not duplicate their SQL. Ordinary feature methods continue to own their transactions. Never call a method that acquires another connection while holding the sole pooled connection.

## 4. Current deployment evidence and integration gates

Baseline evidence below comes from the original homelab configuration. Current live checks and the preview upgrade are recorded in AudioCpp-Contract.md:

| Evidence | Design implication |
| --- | --- |
| audio.cpp is pinned to v0.9.9, commit `488cdc6f4b2e16ce01f000c5d93e717e70c0ff76` | Inspect the pinned API/source, not only latest upstream documentation |
| llama-swap fronts audio.cpp as peer `asr` | Routing aliases and management routes must be tested separately |
| Configured models include `parakeet-tdt`, `parakeet-tdt-vad`, `nemotron-asr`, and `silero-vad` | Model availability is deployment-specific; smaller/larger variants are not automatically installed |
| `lazy_load: false`, `max_loaded_models: 0` | Current deployment preloads models; do not assume Scriberr already controls residency |
| Decoder frontend documents WAV, MP3 and FLAC | Library-supported formats are broader than verified inference inputs |
| Nemotron and VAD configurations document mono 16 kHz requirements | A valid upload is not necessarily a compatible inference input |
| Word timestamps use a details route through `/upstream/...` | Do not assume the standard transcription endpoint returns identical detail |
| Model files are provisioned by `asr-models` and mounted read-only | Loading existing weights and installing new weights are distinct operations |
| Public routing permits `/v1/*` and `/upstream/*` behind API-key authentication | A new control route needs a separate reachability/authentication check |
| llama-swap has a 600-second response-header timeout for ASR | All proxy and client timeouts must be aligned for long recordings |

### Capability verification gate

The pinned v0.9.9 contract was inspected and authenticated health/model discovery checked against the running deployment. See [the detailed capability matrix](AudioCpp-Contract.md). Live inference has since passed for all three ASR variants using synthetic silence. Fake transport tests cover request construction, normalization and failure handling. The deployment has since been upgraded to pinned v0.9.10-preview with native management and `ui_management: true`; unloading remains a separate supported task endpoint.

Do not fabricate upstream endpoints. If a required capability is absent, document the gap and propose a version upgrade or narrow upstream/control-service addition. Do not silently replace API lifecycle control with SSH, Docker socket access, or shell commands inside Scriberr.

Use an administrator-configured, restricted control path. Credentials stay on the backend and must never appear in API responses, profiles, snapshots, logs, or examples. Deployment changes require user authorization; that was separately given in this development session.

## 5. Profiles, preferences, and snapshots

### Profile

Public fields:

```json
{
  "id": "server-generated-uuid",
  "name": "Meeting notes",
  "revision": 3,
  "model_id": "parakeet-tdt",
  "options": {
    "word_timestamps": true
  },
  "created_at": 1798502400,
  "updated_at": 1798588800
}
```

`options` is a Scriberr schema, not a verbatim audio.cpp payload. Only expose fields verified for that model. Reject unknown or incompatible fields rather than ignoring them. If language selection or automatic detection is not supported, omit/reject that field. Model size is represented by a concrete model identity, not an unconstrained numeric size setting.

Profiles are private, owner-scoped, paginated, and revisioned. Updates use an expected revision to prevent silently overwriting another edit. Existing runs remain usable after profile deletion because their snapshots are self-contained.

### Automation preferences

```json
{
  "auto_transcribe": true,
  "default_profile_id": "owned-profile-uuid"
}
```

Enabling automation requires an existing owned profile. Deleting a profile used as the default returns 409 until the user clears or changes that default. Runtime unavailability does not invalidate a saved profile.

Per-upload modes: `default`, `skip`, or `profile` with a profile ID. An explicit `profile` selection queues transcription even when the user's default automation is disabled. Invalid combinations return 400; inaccessible profiles return 404.

Resolve and snapshot the selected profile at upload admission. That makes a long upload stable even if the user edits preferences while it is transferring. At publication, recheck active ownership and local policy eligibility. A deleted source profile can be represented by a null reference while retaining the admitted snapshot. Profile edits do not retroactively revoke admitted work; disabling a model in runtime policy does block dispatch.

### Snapshot contents

Store profile name/revision, selected model ID/family/mode, requested options and snapshot schema version. Omitted options retain upstream defaults; snapshots do not freeze external configuration or weight contents. Store observed runtime version and actual preparation details separately when execution occurs; the health observation cannot establish an atomic upstream execution fingerprint. Never claim an unknown weight digest is known. If the model identity has changed incompatibly, fail with a clear configuration error rather than silently substituting a different model.

## 6. Persistence model

Retain the existing `users`, `sessions`, and `media` tables. Add numbered migrations; do not modify the already-applied initial migration.

```mermaid
erDiagram
    USERS ||--o{ MEDIA : owns
    USERS ||--o{ TRANSCRIPTION_PROFILES : owns
    USERS ||--o| USER_PREFERENCES : configures
    TRANSCRIPTION_PROFILES o|--o{ TRANSCRIPTION_RUNS : sourced_from
    MEDIA ||--o{ TRANSCRIPTION_RUNS : has
    TRANSCRIPTION_RUNS ||--o| TRANSCRIPTS : produces
    TRANSCRIPTS ||--o{ TRANSCRIPT_WORDS : contains
```

| Table | Principal fields and constraints |
| --- | --- |
| `transcription_profiles` | UUID, owner FK, name, revision, model ID, validated options JSON, timestamps; unique name per owner |
| `user_preferences` | User PK/FK, auto flag, nullable default profile reference; enabled implies default exists |
| `transcription_runs` | UUID, media FK, nullable profile FK (`SET NULL`), immutable snapshot JSON, trigger, nullable retry-of FK, status, phase, execution token, cancel timestamp, queue/start/end times, safe failure code, execution provenance |
| `transcripts` | Run ID PK/FK, text, nullable detected language/duration, normalized schema version; at most one result per run |
| `transcript_words` | Run ID FK, ordinal, text, integer start/end milliseconds, nullable confidence; unique `(run_id, ordinal)` |
| `runtime_operations` | UUID, actor ID, kind, target model, state, timestamps, safe outcome; administrative control intent and status |

Derive run ownership through its media record to avoid duplicating owner IDs that can drift. Every run/result SQL query joins media and applies the authenticated owner predicate. Profile/preference writes must verify matching ownership inside the transaction; plain foreign keys alone cannot enforce that relationship.

Useful indexes: owner/profile listing; `(status, created_at, id)` for dispatch; `(media_id, created_at DESC, id DESC)` for history; `(run_id, ordinal)` for word pages. Retain `media_library`.

Use `CHECK` constraints for valid states, positive revisions, valid JSON and consistent timestamps where practical. Ownership, supported options, and legal state transitions also need service-level enforcement. A partial unique index on a constant can enforce at most one nonterminal manual/automatic primary execution (`status IN ('running','cancelling')`) in this initial concurrency model.

No raw inference response is required in the primary schema. If diagnostic capture is later introduced, it needs explicit retention, size limits and private access. Long word lists require paginated reads and bounded inserts; do not return an unbounded transcript-detail payload by default.

## 7. Upload and automatic queue publication

```mermaid
sequenceDiagram
    participant C as Client
    participant L as Library service
    participant D as SQLite
    participant F as Original files
    participant W as Worker
    C->>L: Upload with transcription mode
    L->>D: Validate owner and resolve profile snapshot
    L->>D: Insert uploading intent
    L->>F: Stream, validate, sync and publish original
    L->>D: BEGIN IMMEDIATE
    L->>D: Recheck active owner and publication policy
    L->>D: Mark media ready
    opt Automatic or explicit profile selected
        L->>D: Insert queued run with snapshot
    end
    L->>D: COMMIT
    L-->>C: 201 media and optional run ID
    W->>D: Poll and claim queued work
```

The queue is durable in SQLite and the worker polls it. A future wake signal would be only an optimization. The file remains outside the SQL transaction, using the existing uploading/ready recovery protocol.

An automatic publication transaction that fails must not leave ready media without the required run. Re-read state before cleaning files after an uncertain commit. A lost HTTP response after successful commit leaves both media and run intact.

Preserve uploads when transcription cannot execute: insert a queued run when the runtime is offline; a recognized but incompatible audio input can later fail preparation with an actionable message. Invalid profile selection is rejected before streaming. Queue quotas are checked transactionally at publication; if capacity is exhausted, publish media and a terminal failed run (`queue_limit_exceeded`) in the same transaction rather than discard the original. This is the implemented quota behavior.

The current multipart API accepts one `file` part and rejects extra parts. The extension keeps that contract and put `transcription=default|skip|profile` plus optional `profile_id` in query parameters. Document the response extension with an optional `transcription_run_id`. Do not silently accept arbitrary multipart fields.

## 8. Run lifecycle, dispatch, and results

```mermaid
stateDiagram-v2
    [*] --> queued
    queued --> running: Atomic worker claim
    queued --> cancelled: Cancel before claim
    queued --> failed: Policy or preparation admission failure
    running --> succeeded: Commit validated result
    running --> failed: Execution error or interrupted restart
    running --> cancelling: Cancellation wins state transition
    cancelling --> cancelled: Local work stopped and slot safely released
    succeeded --> [*]
    failed --> [*]
    cancelled --> [*]
```

Phases within `running`: `preparing_audio`, `loading_model`, `transcribing`, `saving_result`. Expose phases, not invented percentage progress. Queued runs may expose a reason such as `runtime_unavailable` or `runtime_reconciling` without pretending to execute.

The worker claims the oldest eligible run in a short immediate transaction, rechecks owner activity/media visibility/model policy, assigns a fresh execution token, and commits before any external work. All later writes compare the run ID, execution token, and expected status.

On success, validate output first, then insert normalized results and transition the run to `succeeded` atomically. Set explicit limits for text bytes, word count, response bytes and transaction batch sizes. If inserts require staging across transactions, staged rows remain private until the final success transition and are removed on failure/restart; public result reads require `succeeded`.

Normalize documented upstream time units to integer milliseconds once in the adapter. Reject non-finite or negative timestamps and end-before-start intervals. Preserve nullable confidence and language instead of inventing values. Overlapping words may be legitimate; do not reject overlaps without a model-specific reason. Treat silence producing an empty transcript as a distinct valid outcome if the upstream response confirms successful processing.

### Cancellation, retry, and restart

- Cancelling a queued run is an atomic terminal transition. Cancelling running work first sets `cancelling`, then signals the local context and any supported upstream cancellation API.
- If success commits before cancellation, cancellation returns a conflict with the terminal state. If cancellation wins first, late success cannot commit.
- HTTP disconnect is not proof of stopped GPU work. If the outcome of Scriberr’s request cannot be established, mark its execution slot `unknown` and block further Scriberr dispatch and automatic unloads until reconciliation or explicit administrative recovery. Do not require the entire shared server to be idle and do not cancel another client’s work.
- A locally cancelled run may become terminal while the runtime remains quarantined. Media deletion must still honor any local reader/preparation handle until it is released.
- A manual retry creates a new queued run referencing the old run and copying its immutable snapshot. Selecting a newer profile instead creates a normal new run.
- On startup, preserve queued runs; mark prior running runs failed with `interrupted`, and complete prior cancellation intent as cancelled. Reconcile the remote runtime before starting new work. Restarting Scriberr does not prove audio.cpp stopped its previous request.
- Proposed account-disable policy: cancel queued work and request cancellation of active work; retain original media and existing results. The worker rechecks active status at claim and before result publication.
- Reject media deletion while queued/running/cancelling work or local input handles remain. Once safe, hide the media, remove the original, then remove the media row and cascade its run/results. Failed file cleanup retains the existing hidden deletion intent.

## 9. Runtime control and model lifecycle

```mermaid
stateDiagram-v2
    [*] --> reconciling
    reconciling --> idle: Known healthy state
    reconciling --> unavailable: Endpoint unavailable
    reconciling --> unknown: Scriberr execution cannot be resolved
    idle --> loading: Model required
    loading --> ready: Model readiness confirmed
    loading --> unavailable: Load fails
    ready --> busy: Dispatch inference
    busy --> ready: Execution confirmed complete
    busy --> unknown: Execution outcome uncertain
    ready --> unloading: Admitted admin unload
    unloading --> idle: Unload confirmed
    unloading --> ready: Upstream action rejected
    ready --> reconciling: External residency change
    unavailable --> reconciling: Bounded health retry
    unknown --> reconciling: Reconciliation or admin recovery
```

The state diagram describes **Scriberr’s control and execution view**, not a complete server-wide state machine. Multiple models and other clients may be active simultaneously. Observed runtime state is not the same as a run's persisted status. Keep desired policy in configuration and obtain actual residency from verified runtime APIs. Never derive GPU residency solely from the last request Scriberr sent.

All Scriberr scheduler and administrator operations pass through its runtime manager. For each run, verify the configured model identity. The verified upstream contract transparently reloads a registered unloaded model when inference starts; the worker uses that path instead of re-registering it. Explicit admin loading uses the complete operator-owned registration. Switching profiles does not automatically unload the previously used model. If capacity is unavailable, record the safe upstream failure on the run; do not evict another loaded model to make room automatically. Profiles do not invoke lifecycle actions themselves.

Other clients can change residency between observation and inference. Treat that as normal contention: revalidate readiness, and only retry pre-dispatch preparation when it is known that inference was not submitted. Once submission may have occurred, use the uncertain-outcome rules. Record model identity/generation when the server exposes it. A readiness check alone cannot guarantee the next request succeeds.

The current deployment preloads several models. Shared management does not require globally replacing this policy. Verify explicit load/unload semantics under the existing preload policy, including whether an unloaded model reloads automatically. Any policy change belongs to a separate deployment decision that accounts for all clients.

### Administrative and automatic unloads

Scriberr administrators retain explicit load and unload controls. Return durable operation IDs for asynchronous operations. Reject conflicts with Scriberr's own active work. Use server-side atomic unload-if-unused or a suitable lease protocol when available; a read-then-unload check has a race with other clients. If the server reports busy, return a conflict rather than repeatedly forcing the action.

When the upstream API permits unload but offers no atomic busy protection, the operation is potentially disruptive. The administrative contract must report that capability limitation and the potential impact of an explicitly requested unload; do not present it as coordinated or automatically safe. Do not bypass server busy rejection or add a force-unload mechanism in the first slice.

Automatic idle unload is off by default. It may be enabled only after verifying a server-side mechanism that prevents disruption to other clients, including clients that did not load the model themselves. “Scriberr loaded it” and “Scriberr has no active jobs” are insufficient conditions. If coordination is unsupported, retain manual controls and leave automatic unload unavailable.

Provide an explicit pause for Scriberr dispatch during maintenance. It does not pause other clients or automatically cancel any inference. Cancellation targets only the matching Scriberr request where the upstream supports request-specific cancellation; never use global model unload as a cancellation shortcut.

Initial limits and policies (queue/inference limits are configurable; concurrency and the five-minute control deadline are fixed in this implementation):

| Limit/policy | Implemented default |
| --- | --- |
| Active Scriberr runs | 1; does not limit other clients |
| Automatic idle unload | Off; no idle-unload scheduler is implemented |
| Load/unload timeout | 5 minutes each |
| Inference timeout | 30 minutes, reconciled with gateway limits |
| Health retry interval | Exponential backoff with jitter, capped at 60 seconds |
| Pending runs per user | 20 |
| Pending runs globally | 100 |
| Queued run maximum age | 24 hours, then fail with `queue_expired` |

Queue order initially remains FIFO even when adjacent runs use different models. Optimizing for fewer switches later needs an explicit starvation bound. A failed run does not automatically cause repeated model unload/load attempts.

A server-side lease, pin or atomic busy guard is useful only if its guarantees cover other callers too. Document its scope and expiry behavior. A Scriberr-only lease cannot protect against clients that bypass it. The local directory lock remains useful for SQLite/filesystem safety but confers no remote ownership.

## 10. Audio compatibility and temporary files

Store original containers accepted by the media library regardless of ASR support. Treat storage validation, decodability, and per-model compatibility as separate checks.

Preparation selects the first audio stream and converts it to mono 16 kHz PCM WAV; this policy is explicit and recorded in execution provenance. Unsupported/corrupt/oversized inputs fail with safe preparation codes. The selected model is never substituted.

Preparation uses FFmpeg, an explicitly accepted deployment dependency. It is bundled in the development Docker image and must be installed separately for native execution. Use fixed argument construction, local file input, no shell interpolation, restricted protocols, output-byte/duration limits, deadlines and cancellation. Discard decoder stderr to avoid leaking private paths/content; return safe error codes.

Temporary derivatives live at `data/work/<run-id>/`, with private permissions and server-generated names. Track available space on the actual temporary volume. Never store credentials or original absolute paths in public run metadata. Clean interrupted work directories under the startup lock; periodic cleanup must not remove live preparation. Success, failure and cancellation all release temporary files. Record actual codec/sample rate/channel conversion in execution provenance.

## 11. HTTP contract

Prefix feature routes with `/api/v1`. Existing authentication, write-origin checks, strict JSON, pagination and safe error envelopes continue to apply.

| Method/path | Result |
| --- | --- |
| `GET /transcription-models` | User-visible allowed models, supported options, input requirements and availability; no credentials or paths |
| `GET /transcription-profiles` | Paginated owned profiles |
| `POST /transcription-profiles` | Create profile, 201 |
| `GET /transcription-profiles/{id}` | Owned profile |
| `PATCH /transcription-profiles/{id}` | Update with expected revision; 409 on stale revision |
| `DELETE /transcription-profiles/{id}` | 204, or 409 if used by automation preferences |
| `GET /me/preferences` | Automation preferences |
| `PUT /me/preferences` | Atomically validate and replace automation preferences |
| `POST /media?transcription=default` | Existing upload plus optional queued-run reference |
| `POST /media/{id}/transcriptions` | `{profile_id}`; snapshot, queue, return 202 and Location |
| `GET /media/{id}/transcriptions` | Paginated run history |
| `GET /transcriptions/{id}` | Owned run status, phase, safe error, snapshot and provenance |
| `POST /transcriptions/{id}/cancel` | 202 while cancelling, 200 when already cancelled, 409 for completed/failed runs |
| `POST /transcriptions/{id}/retry` | New run using original snapshot; 202 |
| `GET /transcriptions/{id}/transcript` | Successful normalized text and metadata; 409 if no completed result |
| `GET /transcriptions/{id}/words` | Paginated successful word timestamps |
| `GET /admin/inference` | Runtime capabilities, observed health, active operation and configured policy |
| `PUT /admin/inference/dispatch` | Pause/resume dispatch; 204 |
| `POST /admin/inference/models/{id}/load` | 202 operation, only if capability verified |
| `POST /admin/inference/models/{id}/unload` | 202 admitted operation; 409 for known contention; disclose coordination limitations and possible impact on other clients |
| `GET /admin/inference/operations/{id}` | Administrative operation status |

These are Scriberr endpoints, not assertions about upstream route names. Unsupported management capabilities return a stable `capability_unavailable` response (501) ; runtime status reports upstream management availability.

Manual run creation and retry should support an `Idempotency-Key`: scope it to actor and operation, persist a request fingerprint and resulting run ID atomically, return the same run on replay, and return 409 for a changed payload. Retention is 24 hours in a dedicated table with expiry cleanup. Upload idempotency remains deferred and must be documented separately.

Use 404 for foreign resources, 409 for conflicts, 400 for locally known incompatible options, 429 for explicit queue-limit rejection, and 503 for unavailable management operations. Inference failure after queuing is represented on the run, not retroactively as an upload HTTP failure. Avoid returning upstream error bodies verbatim.

## 12. Application foundation and operations

Foundation requirements (implemented scope and remaining measurement work are tracked in Implementation-Status.md):

- Typed configuration with documented precedence: defaults, optional config file, environment, explicit CLI flags. Validate bounds and endpoint syntax before opening listeners or starting workers.
- Secret-file/environment support for upstream credentials; never expose them through configuration-read endpoints. Restrict redirects so credentials cannot be forwarded to another host.
- Production TLS verification; administrator-owned endpoint configuration. Users cannot supply upstream URLs. Internal network endpoints are allowed deliberately, not through arbitrary client-controlled requests.
- Request IDs, structured access logs, panic recovery, safe error codes and correlated run/operation IDs. Do not log transcript text, audio bytes, multipart content or authentication headers.
- Separate liveness and core readiness. Inference health is a degraded capability, not a prerequisite for media/account readiness. Health responses must not expose private model paths or stack traces.
- An OpenAPI contract for implemented routes, with examples and compatibility tests. Keep the contract synchronized with implementation.
- Lightweight administrative audit events for credential configuration changes, dispatch controls and model operations. Log actor, target, time and outcome without private transcript content.
- Orderly shutdown: stop dispatch, finish/cancel active work within a deadline, reconcile uncertain upstream execution, clean temporary handles, then close files/database and release the process lock.
- Measurements for queue length, queue wait, preparation/load/inference duration, result sizes, cleanup failures and runtime uncertainty. Avoid unbounded labels containing usernames or run IDs.

Keep server credentials and runtime topology in operator configuration initially. Profiles and per-user automation preferences belong in SQLite. Do not add a browser-editable generic settings database just to store secrets.

Backup remains a stopped-service snapshot of SQLite and original objects together. Temporary work can be discarded and regenerated. Restoring a backup must reconcile old run states and the remote server before dispatch; it must not automatically replay previously running inference.

## 13. Testing and acceptance matrix

Use real temporary SQLite databases and files for domain integration tests; use a controllable fake HTTP inference server for transport/lifecycle tests. Real-server tests are opt-in. Synthetic silence checks transport/lifecycle; non-sensitive supplied speech fixtures are still needed for accuracy and alignment evaluation. Never make normal CI depend on a homelab connection or credentials.

| Area | Required cases |
| --- | --- |
| Migrations | Upgrade existing core DB; preserve users/media; reopen twice; reject unknown versions; constraint/index checks; failed migration rolls back |
| Profiles | Owner/other user/unrelated admin matrix; invalid options; unsupported model; stale revision; deletion; snapshot survives profile edit/delete |
| Preferences | Cannot enable without owned default; cross-user default rejected; default deletion conflicts; disabled automation; each upload override |
| Atomic upload | Crash before file publication, after publication, before transaction commit, after commit before response, and before worker notification; never ready-without-intended-run |
| Admission races | Profile edit/delete during transfer; preferences changed mid-upload; user disabled; model disallowed; queue fills between admission and publication |
| Scheduling | FIFO ties; concurrent enqueue; only one claim; no transaction across I/O; fair progress across model changes; wake-signal loss; queue expiry and quota behavior |
| Idempotency | Concurrent repeated POST; same key/different payload; actor/operation scoping; expiry; retry creates exactly one new run |
| Runtime lifecycle | Cold load, warm reuse, dependency loading, coordinated unload, conflicting admin action, load timeout, partial load, unload failure, stale observed state |
| Shared-server races | Another client loads/unloads between readiness and dispatch; adopts a Scriberr-loaded model; starts inference between idle check and unload; holds a lease; changes configuration; consumes remaining GPU memory |
| Cancellation | Before claim; during preparation/load/inference/result save; completion race; duplicate cancel; late response; upstream continues after disconnect |
| Restart | Exit at each run phase and result-write boundary; orphan temporary files; incomplete runtime operation; remote inference survives application restart |
| Input preparation | Supported containers; corrupt/truncated input; silent audio; no audio stream; stereo/44.1 kHz for mono/16 kHz model; long audio; disk full; decoder timeout |
| Response validation | Wrong content type; malformed JSON; huge body; truncated stream; missing fields; invalid times; unsupported output; empty successful transcript |
| Authorization | Every run/result/word/profile endpoint checked as owner, another user and unrelated admin; no information leakage through errors or counts |
| Failure isolation | Runtime down while login/upload/download work; expired upstream credential; invalid TLS; gateway timeout; media missing while queued |
| Resource limits | Measured peak memory with long uploads/results; bounded response size/word count; bounded temporary disk; queue flood; slow clients |
| Deletion | Reject while nonterminal/locally in use; cancelled result cannot reappear; completed cascade; physical cleanup failure remains retryable |
| Operations | Logs redact secrets/content; health semantics; graceful shutdown; backup/restore with byte comparison; readiness after migration failure |

### Real deployment acceptance gate

1. Verify the pinned upstream routes and capability matrix without changing model residency.
2. In an explicitly scheduled test, exercise load/readiness/transcribe/unload and observe memory reclamation. Loading/unloading is a real operational action, not a read-only probe.
3. Verify both direct inference and the configured proxy path, including details output and timeout behavior.
4. Demonstrate two profiles selecting distinct available model configurations; do not claim model-size switching until distinct sizes are actually provisioned.
5. Upload with automation off/on and each override; confirm original download is unchanged.
6. Kill Scriberr mid-inference while another client remains active; verify restart reconciles Scriberr execution without cancelling unrelated requests, unsafe unloads or duplicate dispatch.
7. Exercise external load/unload and busy-model races. Verify automatic eviction is off by default, contention is visible, and administrative controls truthfully expose the available coordination guarantees.
8. Test account isolation, cancellation and deletion using the deployed API.

## 14. Implementation sequence

| Slice | Deliverable | Exit criterion |
| --- | --- | --- |
| 0: Contract discovery | Verified pinned-version capability matrix, sample responses, lifecycle gaps, deployment transition proposal | Required lifecycle behavior is demonstrably supported or an upstream change is explicitly planned |
| 1: Foundation | Configuration, app wiring, request diagnostics, health and API conventions | Core tests still pass; runtime outage leaves core ready |
| 2: Profiles and preferences | Migration, validation, revisioning, ownership and API | Profiles and automation intent persist without changing existing media behavior |
| 3: Durable runs | Run/result schema, fake-engine worker, cancellation, restart and idempotency | Lifecycle and crash tests pass independently of GPU availability |
| 4: Runtime adapter | Verified inference transport, model control, reconciliation and operations API | Cold/warm/switch/failure cases pass against fake and opt-in real server |
| 5: Automatic upload | Admission snapshot and atomic publication using library orchestration | All publication crash/race cases pass |
| 6: Compatibility and operations | Decide conversion dependency; enforce bounds; finish OpenAPI and deployment docs | Full upload-to-transcript acceptance and backup/restore pass |

Implementation proceeds locally on `core-rebuild` following design approval. Publishing, pushing, tagging and release automation are outside this milestone. The user separately authorized audio.cpp deployment updates, including enabling management and restarting its container.

## 15. Decision record and remaining questions

Private profiles, one selected automatic profile, immutable admission snapshots, explicit retries, FIFO scheduling, one active Scriberr run, and preserving uploads when automatic queue admission fails are implemented. Active media deletion is blocked; disabling an account cancels pending work and prevents late result publication. FFmpeg is an accepted dependency.

Remote request identity, verified cancellation, leases and atomic coordination with other clients remain unavailable in the verified contract. Until those exist, Scriberr conservatively quarantines ambiguous remote execution and requires explicit operator reconciliation. No automatic idle unload, model weight installation, server restart or arbitrary runtime configuration API is included.

Docker supports local development. Homebrew and all release work are deferred. The acceptance matrix above is a target, not a claim that every scenario has passed; current evidence and gaps are recorded in Implementation-Status.md.

## 16. Source references

Repository references:

- [Core design](Scriberr-Core.md)
- [Implemented API](API.md)
- [Initial schema](../internal/db/migrations/001_core.sql)
- [Current startup wiring](../cmd/scriberr/main.go)
- [Current media lifecycle](../internal/media/media.go)

Local deployment references (sibling repository; these links work in the current checkout layout):

- [Homelab deployment notes](../../homelab/README.md)
- [audio.cpp model configuration](../../homelab/stacks/llm/audiocpp/server.json)
- [Pinned audio.cpp image build](../../homelab/stacks/llm/audiocpp/Dockerfile)
- [llama-swap routing](../../homelab/stacks/llm/llama-swap/config.yaml)
- [Inference stack](../../homelab/stacks/llm/compose.yaml)

These deployment sources establish configuration intent. AudioCpp-Contract.md records pinned contract evidence and the narrower read-only observations from the running server.

## Validation evidence added 2026-12-29

[Speech and recovery validation](Validation-2026-12-29.md) records the initial real-speech corpus, full-meeting timings and quality, subprocess faults, and live shared-runtime observations. The ASR adapter streams known-length multipart bodies after a large-upload interoperability failure. The mono 16 kHz AMI recording and the actual prepared upload were byte-identical; upstream and persisted results also matched exactly. This isolates that recording's quality issue from Scriberr preprocessing/result storage, while leaving model-versus-upstream-implementation attribution open. The acceptance matrix above remains a target rather than a claim of comprehensive production readiness.
