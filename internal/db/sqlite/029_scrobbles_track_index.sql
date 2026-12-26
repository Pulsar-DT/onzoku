-- 029 composite index for per-user per-track scrobble history queries
CREATE INDEX IF NOT EXISTS idx_scrobbles_user_track_time
    ON scrobbles(user_id, media_file_id, submission_time DESC);
