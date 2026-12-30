CREATE TABLE transcription_profiles (
 id TEXT PRIMARY KEY, owner_id TEXT NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
 name TEXT NOT NULL CHECK(length(trim(name)) BETWEEN 1 AND 100),
 revision INTEGER NOT NULL DEFAULT 1 CHECK(revision>0),
 model_id TEXT NOT NULL, options TEXT NOT NULL CHECK(json_valid(options)),
 created_at INTEGER NOT NULL DEFAULT(unixepoch()), updated_at INTEGER NOT NULL DEFAULT(unixepoch()),
 UNIQUE(owner_id,name)
) STRICT;
CREATE INDEX profiles_owner ON transcription_profiles(owner_id,created_at DESC,id DESC);
CREATE TABLE user_preferences (
 user_id TEXT PRIMARY KEY REFERENCES users(id),
 auto_transcribe INTEGER NOT NULL DEFAULT 0 CHECK(auto_transcribe IN (0,1)),
 default_profile_id TEXT REFERENCES transcription_profiles(id) ON DELETE RESTRICT,
 CHECK(auto_transcribe=0 OR default_profile_id IS NOT NULL)
) STRICT;
CREATE TABLE transcription_runs (
 id TEXT PRIMARY KEY, media_id TEXT NOT NULL REFERENCES media(id) ON DELETE CASCADE,
 profile_id TEXT REFERENCES transcription_profiles(id) ON DELETE SET NULL,
 snapshot TEXT NOT NULL CHECK(json_valid(snapshot)),
 trigger TEXT NOT NULL CHECK(trigger IN ('manual','upload','retry')),
 retry_of TEXT REFERENCES transcription_runs(id) ON DELETE SET NULL,
 status TEXT NOT NULL CHECK(status IN ('queued','running','cancelling','cancelled','failed','succeeded')),
 phase TEXT NOT NULL DEFAULT '', execution_token TEXT NOT NULL DEFAULT '',
 cancel_requested_at INTEGER, created_at INTEGER NOT NULL DEFAULT(unixepoch()), started_at INTEGER, finished_at INTEGER,
 error_code TEXT NOT NULL DEFAULT '', provenance TEXT NOT NULL DEFAULT '{}' CHECK(json_valid(provenance))
) STRICT;
CREATE INDEX runs_queue ON transcription_runs(status,created_at,id);
CREATE INDEX runs_media ON transcription_runs(media_id,created_at DESC,id DESC);
CREATE UNIQUE INDEX one_active_run ON transcription_runs((1)) WHERE status IN ('running','cancelling');
CREATE TABLE transcripts (
 run_id TEXT PRIMARY KEY REFERENCES transcription_runs(id) ON DELETE CASCADE,
 text TEXT NOT NULL, language TEXT, duration_ms INTEGER, schema_version INTEGER NOT NULL DEFAULT 1
) STRICT;
CREATE TABLE transcript_words (
 run_id TEXT NOT NULL REFERENCES transcripts(run_id) ON DELETE CASCADE,
 ordinal INTEGER NOT NULL CHECK(ordinal>=0), word TEXT NOT NULL,
 start_ms INTEGER NOT NULL CHECK(start_ms>=0), end_ms INTEGER NOT NULL CHECK(end_ms>=start_ms), confidence REAL,
 PRIMARY KEY(run_id,ordinal)
) STRICT;
CREATE TABLE idempotency_keys (
 actor_id TEXT NOT NULL REFERENCES users(id), operation TEXT NOT NULL, key TEXT NOT NULL,
 fingerprint TEXT NOT NULL, run_id TEXT NOT NULL REFERENCES transcription_runs(id) ON DELETE CASCADE,
 expires_at INTEGER NOT NULL, PRIMARY KEY(actor_id,operation,key)
) STRICT;
CREATE INDEX idempotency_expiry ON idempotency_keys(expires_at);
CREATE TABLE inference_state (
 id INTEGER PRIMARY KEY CHECK(id=1), paused INTEGER NOT NULL DEFAULT 0,
 uncertain INTEGER NOT NULL DEFAULT 0, in_flight INTEGER NOT NULL DEFAULT 0
) STRICT;
INSERT INTO inference_state(id) VALUES(1);
CREATE TABLE runtime_operations (
 id TEXT PRIMARY KEY, actor_id TEXT NOT NULL REFERENCES users(id), kind TEXT NOT NULL, model_id TEXT NOT NULL,
 status TEXT NOT NULL, error_code TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL DEFAULT(unixepoch()), finished_at INTEGER
) STRICT;
CREATE TRIGGER block_active_media_delete BEFORE UPDATE OF state ON media
 WHEN NEW.state='deleting' AND EXISTS(SELECT 1 FROM transcription_runs WHERE media_id=OLD.id AND status IN ('queued','running','cancelling'))
 BEGIN SELECT RAISE(ABORT,'media_has_active_runs'); END;
CREATE TRIGGER disable_user_runs AFTER UPDATE OF disabled_at ON users WHEN NEW.disabled_at IS NOT NULL
 BEGIN
 UPDATE transcription_runs SET status='cancelled',finished_at=unixepoch(),error_code='account_disabled'
 WHERE status='queued' AND media_id IN (SELECT id FROM media WHERE owner_id=NEW.id);
 UPDATE transcription_runs SET status='cancelling',cancel_requested_at=unixepoch()
 WHERE status='running' AND media_id IN (SELECT id FROM media WHERE owner_id=NEW.id);
 END;
