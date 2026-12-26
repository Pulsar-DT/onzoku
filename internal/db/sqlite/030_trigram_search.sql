-- 030 FTS5 trigram index for fast substring search (len >= 3) across CJK, diacritics, and mid-word matches
CREATE VIRTUAL TABLE IF NOT EXISTS search_trigram USING fts5(
    item_id UNINDEXED,
    item_type UNINDEXED,
    text_content,
    tokenize='trigram remove_diacritics 1'
);

-- Initial backfill from existing search_index rows
INSERT INTO search_trigram(item_id, item_type, text_content)
SELECT item_id, item_type, text_content FROM search_index;

CREATE TRIGGER IF NOT EXISTS search_trigram_insert_artist AFTER INSERT ON artist BEGIN
    INSERT INTO search_trigram(item_id, item_type, text_content)
    VALUES (new.id, 'artist', COALESCE(new.name, '') || ' ' || COALESCE(new.biography, ''));
END;

CREATE TRIGGER IF NOT EXISTS search_trigram_delete_artist AFTER DELETE ON artist BEGIN
    DELETE FROM search_trigram WHERE item_id = old.id AND item_type = 'artist';
END;

CREATE TRIGGER IF NOT EXISTS search_trigram_update_artist AFTER UPDATE OF name, biography ON artist BEGIN
    DELETE FROM search_trigram WHERE item_id = old.id AND item_type = 'artist';
    INSERT INTO search_trigram(item_id, item_type, text_content)
    VALUES (new.id, 'artist', COALESCE(new.name, '') || ' ' || COALESCE(new.biography, ''));
END;

CREATE TRIGGER IF NOT EXISTS search_trigram_insert_album AFTER INSERT ON album BEGIN
    INSERT INTO search_trigram(item_id, item_type, text_content)
    VALUES (new.id, 'album', COALESCE(new.name, '') || ' ' || COALESCE(new.album_artist, '') || ' ' || COALESCE(new.description, ''));
END;

CREATE TRIGGER IF NOT EXISTS search_trigram_delete_album AFTER DELETE ON album BEGIN
    DELETE FROM search_trigram WHERE item_id = old.id AND item_type = 'album';
END;

CREATE TRIGGER IF NOT EXISTS search_trigram_update_album AFTER UPDATE OF name, album_artist, description ON album BEGIN
    DELETE FROM search_trigram WHERE item_id = old.id AND item_type = 'album';
    INSERT INTO search_trigram(item_id, item_type, text_content)
    VALUES (new.id, 'album', COALESCE(new.name, '') || ' ' || COALESCE(new.album_artist, '') || ' ' || COALESCE(new.description, ''));
END;

CREATE TRIGGER IF NOT EXISTS search_trigram_insert_track AFTER INSERT ON media_file BEGIN
    INSERT INTO search_trigram(item_id, item_type, text_content)
    VALUES (new.id, 'track', COALESCE(new.title, '') || ' ' || COALESCE(new.artist, '') || ' ' || COALESCE(new.album, '') || ' ' || COALESCE(new.genre, ''));
END;

CREATE TRIGGER IF NOT EXISTS search_trigram_delete_track AFTER DELETE ON media_file BEGIN
    DELETE FROM search_trigram WHERE item_id = old.id AND item_type = 'track';
END;

CREATE TRIGGER IF NOT EXISTS search_trigram_update_track AFTER UPDATE OF title, artist, album, genre ON media_file BEGIN
    DELETE FROM search_trigram WHERE item_id = old.id AND item_type = 'track';
    INSERT INTO search_trigram(item_id, item_type, text_content)
    VALUES (new.id, 'track', COALESCE(new.title, '') || ' ' || COALESCE(new.artist, '') || ' ' || COALESCE(new.album, '') || ' ' || COALESCE(new.genre, ''));
END;
