-- 033 Collaborative playlists (viewer/editor roles) and per-user shared smart playlists

ALTER TABLE playlist_allowed_user
    ADD COLUMN IF NOT EXISTS role TEXT NOT NULL DEFAULT 'viewer';

CREATE TABLE IF NOT EXISTS smart_playlist_allowed_user (
    smart_playlist_id TEXT NOT NULL REFERENCES smart_playlists(id) ON DELETE CASCADE,
    user_id VARCHAR(255) NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
    role TEXT NOT NULL DEFAULT 'viewer',
    PRIMARY KEY (smart_playlist_id, user_id)
);

CREATE INDEX IF NOT EXISTS idx_smart_playlist_allowed_user_user
    ON smart_playlist_allowed_user(user_id);
