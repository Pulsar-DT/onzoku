ALTER TABLE scan_file ADD COLUMN hash text not null default '';

ALTER TABLE scan ADD COLUMN library_id integer not null default 0;

ALTER TABLE album ADD COLUMN cover_source varchar default '' not null;

ALTER TABLE media_file ADD COLUMN mbz_album_release_id text not null default '';
