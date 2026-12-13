-- Scope FTS5 UPDATE triggers to indexed text columns only so non-text updates
-- (cover art, lyrics, moods, release type, updated_at, etc.) do not trigger full FTS5 rescans.
DROP TRIGGER IF EXISTS search_update_artist;
CREATE TRIGGER search_update_artist AFTER UPDATE OF name, biography ON artist BEGIN
    UPDATE search_index SET text_content = new.name || ' ' || new.biography
    WHERE item_id = new.id AND item_type = 'artist';
END;

DROP TRIGGER IF EXISTS search_update_album;
CREATE TRIGGER search_update_album AFTER UPDATE OF name, album_artist, description ON album BEGIN
    UPDATE search_index SET text_content = new.name || ' ' || new.album_artist || ' ' || new.description
    WHERE item_id = new.id AND item_type = 'album';
END;

DROP TRIGGER IF EXISTS search_update_track;
CREATE TRIGGER search_update_track AFTER UPDATE OF title, artist, album, genre ON media_file BEGIN
    UPDATE search_index SET text_content = new.title || ' ' || new.artist || ' ' || new.album || ' ' || new.genre
    WHERE item_id = new.id AND item_type = 'track';
END;

-- Hot query indexes for pagination, album/artist sorting, starred lists, and listening stats.
CREATE INDEX IF NOT EXISTS idx_media_file_lib_created ON media_file(library_id, created_at DESC, id);
CREATE INDEX IF NOT EXISTS idx_media_file_sort_title_raw ON media_file(sort_title, id);
CREATE INDEX IF NOT EXISTS idx_album_lib_sort_name ON album(library_id, sort_album_name);
CREATE INDEX IF NOT EXISTS idx_album_lib_genre_sort ON album(library_id, genre, sort_album_name);
CREATE INDEX IF NOT EXISTS idx_album_lib_release_created ON album(library_id, release_date DESC, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_artist_sort_name_raw ON artist(sort_artist_name, id);
CREATE INDEX IF NOT EXISTS idx_track_stats_user_starred_at ON track_stats(user_id, starred, starred_at DESC);
CREATE INDEX IF NOT EXISTS idx_album_stats_user_starred_at ON album_stats(user_id, starred, starred_at DESC);
CREATE INDEX IF NOT EXISTS idx_artist_stats_user_starred_at ON artist_stats(user_id, starred, starred_at DESC);
CREATE INDEX IF NOT EXISTS idx_scrobbles_user_time_track ON scrobbles(user_id, submission_time, media_file_id);
