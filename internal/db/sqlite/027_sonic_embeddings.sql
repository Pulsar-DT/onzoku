CREATE TABLE IF NOT EXISTS sonic_embedding (
    media_file_id TEXT PRIMARY KEY REFERENCES media_file(id) ON DELETE CASCADE,
    embedding     BLOB NOT NULL,
    dims          INTEGER NOT NULL,
    mood          TEXT NOT NULL DEFAULT '',
    energy        REAL NOT NULL DEFAULT 0,
    brightness    REAL NOT NULL DEFAULT 0,
    bpm           REAL NOT NULL DEFAULT 0,
    analyzed_at   DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
