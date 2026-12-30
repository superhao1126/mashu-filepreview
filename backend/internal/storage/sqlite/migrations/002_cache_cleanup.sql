ALTER TABLE previews ADD COLUMN last_accessed_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE previews ADD COLUMN source_size INTEGER NOT NULL DEFAULT 0;
UPDATE previews SET last_accessed_at = updated_at WHERE last_accessed_at = 0;
CREATE INDEX IF NOT EXISTS preview_cache_lru ON previews (status, last_accessed_at, updated_at, id);
