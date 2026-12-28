-- Fresh Scriberr database only. The migration runner owns the transaction.
-- Set PRAGMA foreign_keys = ON on every connection before BEGIN.
-- All timestamps are UTC Unix seconds. IDs are canonical lowercase UUIDv4.
CREATE TABLE users (
    id TEXT PRIMARY KEY,
    username TEXT NOT NULL COLLATE NOCASE UNIQUE
        CHECK (length(username) BETWEEN 1 AND 64
               AND username NOT GLOB '*[^a-zA-Z0-9_.-]*'),
    password_hash TEXT NOT NULL,
    role TEXT NOT NULL DEFAULT 'user' CHECK (role IN ('admin','user')),
    disabled_at INTEGER,
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
) STRICT;

CREATE TABLE sessions (
    token_hash BLOB PRIMARY KEY CHECK (length(token_hash) = 32),
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at INTEGER NOT NULL
) STRICT;
CREATE INDEX sessions_user ON sessions(user_id);
CREATE INDEX sessions_expiry ON sessions(expires_at);

-- The media ID doubles as the immutable local object key.
-- Incomplete uploads never appear in the library.
CREATE TABLE media (
    id TEXT PRIMARY KEY,
    owner_id TEXT NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    name TEXT NOT NULL CHECK (length(trim(name)) BETWEEN 1 AND 255),
    original_filename TEXT NOT NULL CHECK (length(original_filename) BETWEEN 1 AND 255),
    content_type TEXT,
    size_bytes INTEGER CHECK (size_bytes > 0),
    state TEXT NOT NULL DEFAULT 'uploading'
        CHECK (state IN ('uploading','ready','deleting')),
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    CHECK (state <> 'ready' OR
           (size_bytes IS NOT NULL AND content_type IS NOT NULL AND length(content_type) > 0))
) STRICT;

CREATE INDEX media_library ON media(owner_id, state, created_at DESC, id DESC);
