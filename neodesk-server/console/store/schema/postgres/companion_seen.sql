CREATE TABLE IF NOT EXISTS companion_seen (
    device_id TEXT PRIMARY KEY,
    kind TEXT NOT NULL,
    version TEXT NOT NULL DEFAULT '',
    bundle TEXT NOT NULL DEFAULT '',
    seen_at BIGINT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_companion_seen_bundle ON companion_seen (kind, bundle, seen_at);
CREATE INDEX IF NOT EXISTS idx_companion_seen_at ON companion_seen (seen_at);
