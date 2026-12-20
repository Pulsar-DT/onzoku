-- 028 Wave 2B: webhooks, M3U synced playlists, per-user shared playlists, media chapters

CREATE TABLE IF NOT EXISTS webhooks (
    id TEXT PRIMARY KEY,
    url TEXT NOT NULL,
    secret TEXT NOT NULL DEFAULT '',
    events TEXT NOT NULL DEFAULT '[]',
    enabled BOOLEAN NOT NULL DEFAULT 1,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

ALTER TABLE playlist ADD COLUMN source_path TEXT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_playlist_source_path
    ON playlist(source_path) WHERE source_path IS NOT NULL;

CREATE TABLE IF NOT EXISTS playlist_allowed_user (
    playlist_id VARCHAR(255) NOT NULL REFERENCES playlist(id) ON DELETE CASCADE,
    user_id VARCHAR(255) NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    PRIMARY KEY (playlist_id, user_id)
);
CREATE INDEX IF NOT EXISTS idx_playlist_allowed_user_user
    ON playlist_allowed_user(user_id);

CREATE TABLE IF NOT EXISTS media_chapters (
    media_file_id VARCHAR(255) NOT NULL REFERENCES media_file(id) ON DELETE CASCADE,
    chapter_index INTEGER NOT NULL,
    start_ms INTEGER NOT NULL DEFAULT 0,
    end_ms INTEGER NOT NULL DEFAULT 0,
    title TEXT NOT NULL DEFAULT '',
    artist TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL DEFAULT 'embedded',
    PRIMARY KEY (media_file_id, chapter_index)
);
CREATE INDEX IF NOT EXISTS idx_media_chapters_media
    ON media_chapters(media_file_id);
