-- 031 Multi-target ListenBrainz-compatible scrobbling endpoints per user (Maloja, Koito, self-hosted LB, etc.)

CREATE TABLE IF NOT EXISTS user_scrobble_targets (
    id TEXT PRIMARY KEY,
    user_id VARCHAR(255) NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
    name TEXT NOT NULL DEFAULT '',
    base_url TEXT NOT NULL,
    token TEXT NOT NULL,
    username TEXT NOT NULL DEFAULT '',
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    scrobble_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    now_playing_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    love_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_user_scrobble_targets_user
    ON user_scrobble_targets(user_id);

ALTER TABLE scrobble_outbox ALTER COLUMN service TYPE VARCHAR(128);
