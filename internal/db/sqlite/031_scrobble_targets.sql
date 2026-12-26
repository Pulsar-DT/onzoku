-- 031 Multi-target ListenBrainz-compatible scrobbling endpoints per user (Maloja, Koito, self-hosted LB, etc.)

CREATE TABLE IF NOT EXISTS user_scrobble_targets (
    id TEXT PRIMARY KEY,
    user_id VARCHAR(255) NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    name TEXT NOT NULL DEFAULT '',
    base_url TEXT NOT NULL,
    token TEXT NOT NULL,
    username TEXT NOT NULL DEFAULT '',
    enabled BOOLEAN NOT NULL DEFAULT 1,
    scrobble_enabled BOOLEAN NOT NULL DEFAULT 1,
    now_playing_enabled BOOLEAN NOT NULL DEFAULT 1,
    love_enabled BOOLEAN NOT NULL DEFAULT 1,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_user_scrobble_targets_user
    ON user_scrobble_targets(user_id);
