CREATE TABLE smart_playlists (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    comment TEXT NOT NULL DEFAULT '',
    public BOOLEAN NOT NULL DEFAULT FALSE,
    rules_json TEXT NOT NULL,
    sort_by TEXT NOT NULL DEFAULT 'recently_added',
    max_items INTEGER NOT NULL DEFAULT 100,
    created_at TIMESTAMP NOT NULL,
    updated_at TIMESTAMP NOT NULL
);

CREATE INDEX idx_smart_playlists_user ON smart_playlists(user_id);
