CREATE TABLE IF NOT EXISTS previews (
    id TEXT PRIMARY KEY,
    scope TEXT NOT NULL,
    digest TEXT NOT NULL,
    format TEXT NOT NULL,
    profile TEXT NOT NULL,
    name TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('waiting', 'converting', 'ready', 'failed')),
    error_code TEXT NOT NULL DEFAULT '',
    artifact_size INTEGER NOT NULL DEFAULT 0,
    queued_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    UNIQUE (scope, digest, format, profile)
);
CREATE INDEX IF NOT EXISTS preview_queue ON previews (status, queued_at, id);
