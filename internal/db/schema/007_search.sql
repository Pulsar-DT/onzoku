-- Search tables

CREATE VIRTUAL TABLE search_index USING fts5(
       item_id,
       item_type,
       text_content,
       tokenize='porter unicode61 remove_diacritics 1'
);

-- Triggers for artists
CREATE TRIGGER search_insert_artist AFTER INSERT ON artist BEGIN
    INSERT INTO search_index(item_id, item_type, text_content)
    VALUES (new.id, 'artist', new.name || ' ' || new.biography);
END;

CREATE TRIGGER search_delete_artist AFTER DELETE ON artist BEGIN
    DELETE FROM search_index WHERE item_id = old.id AND item_type = 'artist';
END;

CREATE TRIGGER search_update_artist AFTER UPDATE ON artist BEGIN
    UPDATE search_index SET text_content = new.name || ' ' || new.biography
    WHERE item_id = new.id AND item_type = 'artist';
END;

-- Triggers for albums
CREATE TRIGGER search_insert_album AFTER INSERT ON album BEGIN
    INSERT INTO search_index(item_id, item_type, text_content)
    VALUES (new.id, 'album', new.name || ' ' || new.album_artist || ' ' || new.description);
END;

CREATE TRIGGER search_delete_album AFTER DELETE ON album BEGIN
    DELETE FROM search_index WHERE item_id = old.id AND item_type = 'album';
END;

CREATE TRIGGER search_update_album AFTER UPDATE ON album BEGIN
    UPDATE search_index SET text_content = new.name || ' ' || new.album_artist || ' ' || new.description
    WHERE item_id = new.id AND item_type = 'album';
END;

-- Triggers for tracks
CREATE TRIGGER search_insert_track AFTER INSERT ON media_file BEGIN
    INSERT INTO search_index(item_id, item_type, text_content)
    VALUES (new.id, 'track', new.title || ' ' || new.artist || ' ' || new.album || ' ' || new.genre);
END;

CREATE TRIGGER search_delete_track AFTER DELETE ON media_file BEGIN
    DELETE FROM search_index WHERE item_id = old.id AND item_type = 'track';
END;

CREATE TRIGGER search_update_track AFTER UPDATE ON media_file BEGIN
    UPDATE search_index SET text_content = new.title || ' ' || new.artist || ' ' || new.album || ' ' || new.genre
    WHERE item_id = new.id AND item_type = 'track';
END;