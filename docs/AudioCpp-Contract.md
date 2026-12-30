# audio.cpp integration contract

Checked 2026-12-29. This is development integration evidence, not a release qualification.

## Version and deployment

The original homelab image was v0.9.9, commit `488cdc6f4b2e16ce01f000c5d93e717e70c0ff76`. The homelab deployment now runs the latest release, **v0.9.10-preview**, pinned to `0e4a6bba947490b0637ea70296db5a4ac474db5a`. Upstream calls it a development checkpoint; interfaces can change before the next stable release. Never use a floating `latest` tag to establish compatibility.

The health, model discovery, detailed transcription, selected-model unload, and model-load path definitions are identical between the two pinned OpenAPI contracts. The preview adds offline cancellation on client disconnect, but that is not a request-status/reconciliation API. Scriberr still cannot prove a timed-out gateway request stopped upstream, so uncertainty quarantine remains necessary.

Sources:

- [Latest preview release](https://github.com/0xShug0/audio.cpp/releases/tag/v0.9.10-preview)
- [Pinned preview server contract](https://github.com/0xShug0/audio.cpp/blob/0e4a6bba947490b0637ea70296db5a4ac474db5a/app/server/server_contract.json)
- [Pinned preview server configuration](https://github.com/0xShug0/audio.cpp/blob/0e4a6bba947490b0637ea70296db5a4ac474db5a/app/server/README.md)
- [Original v0.9.9 contract](https://github.com/0xShug0/audio.cpp/blob/488cdc6f4b2e16ce01f000c5d93e717e70c0ff76/app/server/server_contract.json)

## Verified capabilities and adapter policy

| Capability | Contract | Scriberr behavior |
| --- | --- | --- |
| Health | `GET /health`; status, version, git, ui_management | Bounded probe; library readiness is independent of ASR |
| Discovery | `GET /v1/models`; data with IDs, family, mode, loaded | Match the operator allowlist; do not expose paths or registration objects |
| Transcription | `POST /v1/audio/transcriptions/details`; multipart model, file, options, stream | Private prepared mono 16 kHz PCM WAV; bounded request and response |
| Offline result | text, optional language, sample_rate and words; timing.audio_duration_ms | Validate bounds; sample offsets converted to integer milliseconds |
| Streaming result | SSE; final `transcript.text.done` | Require complete final result; bounded line/response size |
| Explicit load | `POST /v1/models/load`; full registration or installed package | Requires native-management build, `ui_management: true`, and operator-supplied registration |
| Explicit unload | `POST /v1/tasks/unload_models`; model_ids list | Unload only the requested allowlisted model; retain registration; next inference may reload |
| Request cancellation | Preview disconnect cancellation; no verified request-specific HTTP reconciliation endpoint | Cancel locally, reject late results, quarantine uncertain remote execution |
| Shared coordination | No verified lease, pin, or conditional unload contract | Serialize only Scriberr work; no automatic eviction or idle unload |
| Weight provisioning | Separate management facility | Outside this milestone; no download/install/delete API exposed by Scriberr |

A successful health request alone does not establish that explicit loading is available. The original image lacked `AUDIOCPP_BUILD_NATIVE_MODEL_MANAGER=ON`: enabling `ui_management` caused startup failure. The setting was rolled back and v0.9.9 service health restored. The preview was then built separately with native management, tested in an isolated container, and deployed with `ui_management: true` and `models_root: /models`. The explicit models root is necessary because the nonroot image cannot create `/app/models`. The existing model volume remains read-only; no weights were installed or changed. Health and all four preloaded model IDs were verified after the switch. Only audio.cpp was recreated; the prior image and backed-up configuration remain available for rollback.

The homelab proxy is `https://llm.rkth.io`, with `/upstream/asr/<model-id>` passthrough and bearer authentication. The key comes from the environment or a secret file and is never included in public configuration responses. The current gateway response-header deadline is 600 seconds; raising only Scriberr's inference timeout cannot extend it. POST gateway/server errors are treated conservatively as uncertain remote execution.

The homelab example includes complete operator-owned registrations, preserving the VAD variant's session and default request options. This avoids reconfiguring a shared model from an incomplete discovery response. Other clients can still change residency or registration between discovery and execution; no distributed ownership guarantee is claimed.

## Models and result semantics

- `parakeet-tdt` and `parakeet-tdt-vad`: offline Parakeet TDT. Chunk modes are supported; language selection is not exposed. `chunk_seconds` maps to the request option `audio_chunk_duration_sec`, which controls the **VAD** maximum chunk duration. Fixed-window size instead comes from the operator-owned session option `parakeet_tdt.audio_chunk_duration_sec` (with left/right context settings); the request duration does not resize fixed windows. The VAD registration retains its Silero dependency.
- `nemotron-asr`: streaming Nemotron ASR, with language and timestamp options. Upstream word-like entries may be tokenizer pieces; these are not promised to be linguistically segmented words.
- `silero-vad` is an upstream dependency/task model and is not a selectable transcription profile.

Profile selection supports any operator-provisioned IDs in the two supported families, including alternate sizes. Model weight digests are not available in the verified runtime response; provenance records the engine version/git observed by the pre-claim health probe, model ID/family and actual preparation format without inventing a digest. The version observation is not an atomic execution fingerprint: another client can change the shared server between probing and inference.

## Validation evidence

Authenticated v0.9.9 health and discovery returned the expected four models. A temporary local Scriberr instance completed profile creation, default automation selection, silent WAV upload, real transcription with Parakeet, Parakeet VAD and streaming Nemotron, unchanged original download, graceful restart, and transcript persistence. The one-second synthetic silence fixture validates the integration, not recognition accuracy or word alignment quality.

On the preview, the same three end-to-end checks passed. An explicit Parakeet unload/load cycle through Scriberr also passed and restored loaded residency. See [implementation status](Implementation-Status.md). Real long recordings, speech accuracy, shared-client stress and GPU capacity remain separate acceptance work.

## Large-upload interoperability (2026-12-29)

A 75,055,832-byte, 39-minute AMI recording exposed a gateway-path failure with unknown-length/chunked multipart requests: HTTP 502, peer connection reset while writing to audio.cpp. The same recording worked with a declared content length. Scriberr now constructs only the small multipart header/footer in memory and streams the prepared file between them with an exact `Content-Length`. It does not buffer the full recording or silently retry a failed POST. A 75 MiB sparse-file regression checks multipart length and file bytes.

Separately, sending the full meeting to unchunked/full-context Parakeet returned HTTP 500 (`cannot allocate graph activation workspace`); the server logged an attempted ~86 GiB allocation on a 24 GiB GPU. Use a bounded upstream long-form mode for this workload. Both VAD Parakeet and streaming Nemotron completed the full meeting after the upload fix. Detailed quality and failure evidence is recorded in `Validation-2026-12-29.md`.
