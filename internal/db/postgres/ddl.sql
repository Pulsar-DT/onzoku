-- 000 core
CREATE TABLE IF NOT EXISTS library (
    id bigserial primary key,
    name text not null unique,
    path text not null unique,
    last_scan_at timestamptz default '1970-01-01 00:00:00' not null,
    full_scan_in_progress boolean default false not null,
    total_songs bigint default 0 not null,
    total_albums bigint default 0 not null,
    total_artists bigint default 0 not null,
    total_size bigint default 0 not null,
    total_duration double precision default 0,
    user_id varchar default '' not null,
    created_at timestamptz default current_timestamp not null,
    updated_at timestamptz default current_timestamp not null
);
INSERT INTO library(id, name, path)
SELECT 1, 'Music Library', '/music'
WHERE NOT EXISTS (SELECT 1 FROM library)
ON CONFLICT DO NOTHING;
SELECT setval(pg_get_serial_sequence('library', 'id'), GREATEST((SELECT COALESCE(MAX(id), 1) FROM library), 1));
CREATE TABLE IF NOT EXISTS folder (
    id varchar not null primary key,
    library_id bigint not null references library(id) on delete cascade,
    parent_id varchar default '' not null,
    name varchar default '' not null,
    num_audio_files bigint default 0 not null,
    modified_at timestamptz default current_timestamp not null,
    created_at timestamptz default current_timestamp not null
);
CREATE INDEX IF NOT EXISTS idx_folder_parent on folder(parent_id);
CREATE INDEX IF NOT EXISTS idx_folder_library on folder(library_id);

-- 001 artists
CREATE TABLE IF NOT EXISTS artist (
    id varchar(255) not null primary key,
    name varchar(255) DEFAULT '' not null,
    full_text text DEFAULT '',
    biography text DEFAULT '' not null,
    small_image_url text DEFAULT '' not null,
    medium_image_url text DEFAULT '' not null,
    large_image_url text DEFAULT '' not null,
    external_url text DEFAULT '' not null,
    order_artist_name varchar DEFAULT '' not null,
    sort_artist_name varchar DEFAULT '' not null,
    mbz_artist_id varchar DEFAULT '' not null,
    disambiguation varchar DEFAULT '' not null,
    missing boolean DEFAULT FALSE not null,
    similar_artists jsonb DEFAULT '[]' not null,
    external_info_updated_at timestamptz,
    created_at timestamptz,
    updated_at timestamptz
);
DO $$
BEGIN
    IF EXISTS (
        SELECT 1
        FROM information_schema.columns
        WHERE table_schema = current_schema()
          AND table_name = 'artist'
          AND column_name = 'missing'
          AND data_type <> 'boolean'
    ) THEN
        ALTER TABLE artist ALTER COLUMN missing DROP DEFAULT;
        ALTER TABLE artist ALTER COLUMN missing TYPE boolean USING (missing <> 0);
        ALTER TABLE artist ALTER COLUMN missing SET DEFAULT FALSE;
    END IF;
END $$;
CREATE INDEX IF NOT EXISTS idx_artist_name on artist (name);
CREATE INDEX IF NOT EXISTS idx_artist_sort on artist(lower(coalesce(nullif(sort_artist_name,''), order_artist_name)));
CREATE INDEX IF NOT EXISTS idx_artist_mbz on artist (mbz_artist_id);
CREATE TABLE IF NOT EXISTS library_artist (
    library_id bigint not null references library(id) on delete cascade,
    artist_id varchar not null references artist(id) on delete cascade,
    stats text DEFAULT '{}',
    constraint library_artist_ux unique (library_id, artist_id)
);

-- 002 albums
CREATE TABLE IF NOT EXISTS album (
    id varchar(255) not null primary key,
    library_id bigint not null references library(id),
    name varchar(255) default '' not null,
    version varchar(255) default '' not null,
    mbz_album_id varchar default '' not null,
    mbz_release_group_id varchar default '' not null,
    album_artist varchar(255) default '' not null,
    album_artist_id varchar(255) NULL references artist(id) on delete set null,
    artists_json jsonb default '[]' not null,
    display_artist varchar(255) default '' not null,
    min_year int default 0 not null,
    max_year int default 0 not null,
    original_release_date varchar(10) default '' not null,
    release_date varchar(10) default '' not null,
    created_at timestamptz,
    updated_at timestamptz,
    played_at timestamptz,
    embed_art_path text default '' not null,
    cover_source varchar default '' not null,
    compilation bool default FALSE not null,
    genre varchar(255) default '' not null,
    genres_json jsonb default '[]' not null,
    moods_json jsonb default '[]' not null,
    record_labels_json jsonb default '[]' not null,
    release_types_json jsonb default '[]' not null,
    description text default '' not null,
    small_image_url text default '' not null,
    medium_image_url text default '' not null,
    large_image_url text default '' not null,
    song_count int default 0 not null,
    duration double precision default 0 not null,
    size bigint default 0 not null,
    play_count bigint default 0 not null,
    user_rating bigint default 0 not null,
    order_album_name varchar default '' not null,
    order_album_artist_name varchar default '' not null,
    sort_album_name varchar default '' not null,
    sort_album_artist_name varchar default '' not null,
    explicit_status varchar(50) default '' not null,
    disc_titles_json jsonb default '[]' not null,
    enriched_release_type varchar(50) default '' not null,
    enriched_release_type_source varchar(32) default '' not null
);
CREATE INDEX IF NOT EXISTS idx_album_name on album(name);
CREATE INDEX IF NOT EXISTS idx_album_artist_id on album(album_artist_id);
CREATE INDEX IF NOT EXISTS idx_album_sort on album(lower(coalesce(nullif(sort_album_name,''), order_album_name)));
CREATE INDEX IF NOT EXISTS idx_album_year on album(max_year);
CREATE TABLE IF NOT EXISTS album_artists(
    album_id varchar not null references album(id) on delete cascade,
    artist_id varchar not null references artist(id) on delete cascade,
    role varchar default '' not null,
    constraint album_artists_pk unique (album_id, artist_id, role)
);

-- 003 tracks
CREATE TABLE IF NOT EXISTS media_file (
    id varchar(255) not null primary key,
    library_id bigint references library(id),
    folder_id varchar default '' not null,
    path text default '' not null,
    embed_art_path text default '' not null,
    size bigint default 0 not null,
    suffix varchar(255) default '' not null,
    birth_time timestamptz default current_timestamp,
    duration double precision default 0 not null,
    bit_rate bigint default 0 not null,
    sample_rate bigint default 0 not null,
    channels bigint default 0 not null,
    bit_depth bigint default 0 not null,
    bpm bigint default 0 not null,
    rg_album_gain double precision,
    rg_album_peak double precision,
    rg_track_gain double precision,
    rg_track_peak double precision,
    rg_base_gain double precision,
    rg_fallback_gain double precision,
    title varchar(255) default '' not null,
    album varchar(255) default '' not null,
    artist varchar(255) default '' not null,
    artist_id varchar(255) NULL references artist(id) on delete set null,
    album_artist varchar(255) default '' not null,
    album_id varchar(255) NULL references album(id) on delete cascade,
    genre varchar(255) default '' not null,
    year bigint default 0 not null,
    release_date varchar(10) default '' not null,
    original_release_date varchar(10) default '' not null,
    version varchar(255) default '' not null,
    mbz_release_group_id varchar(255) default '' not null,
    label varchar(255) default '' not null,
    release_type varchar(255) default '' not null,
    genres_json jsonb default '[]' not null,
    artists_json jsonb default '[]' not null,
    album_artists_json jsonb default '[]' not null,
    contributors_json jsonb default '[]' not null,
    moods_json jsonb default '[]' not null,
    isrc_json jsonb default '[]' not null,
    track_number bigint default 0 not null,
    disc_number bigint default 0 not null,
    order_title varchar default '' not null,
    sort_title varchar default '' not null,
    sort_name varchar default '' not null,
    lyrics jsonb default '[]' not null,
    comment varchar default '' not null,
    mbz_recording_id varchar default '' not null,
    mbz_track_id varchar default '' not null,
    mbz_album_release_id varchar default '' not null,
    explicit_status varchar(50) default '' not null,
    display_artist varchar(255) default '' not null,
    display_album_artist varchar(255) default '' not null,
    display_composer varchar(255) default '' not null,
    groupings_json jsonb default '[]' not null,
    work varchar(255) default '' not null,
    mbz_work_id varchar default '' not null,
    movement_name varchar(255) default '' not null,
    movement_number bigint default 0 not null,
    movement_count bigint default 0 not null,
    disc_subtitle varchar(255) default '' not null,
    disc_art_path text default '' not null,
    disambiguation varchar(255) default '' not null,
    created_at timestamptz,
    updated_at timestamptz,
    played_at timestamptz
);
CREATE INDEX IF NOT EXISTS idx_media_file_path_nocase on media_file (lower(path));
CREATE INDEX IF NOT EXISTS idx_media_file_album_id on media_file(album_id);
CREATE INDEX IF NOT EXISTS idx_media_file_artist_id on media_file(artist_id);
CREATE INDEX IF NOT EXISTS idx_media_file_genre on media_file(genre);
CREATE INDEX IF NOT EXISTS idx_media_file_sort_title on media_file(lower(coalesce(nullif(sort_title,''), order_title)));
CREATE TABLE IF NOT EXISTS media_file_artists(
    media_file_id varchar not null references media_file(id) on delete cascade,
    artist_id varchar not null references artist(id) on delete cascade,
    role varchar default '' not null,
    constraint artist_tracks_ux unique(artist_id, media_file_id, role)
);

-- 004 users
CREATE TABLE IF NOT EXISTS "user" (
    id varchar(255) not null primary key,
    user_name varchar(255) default '' not null unique,
    name varchar(255) default '' not null,
    email varchar(255) default '' not null,
    password varchar(255) default '' not null,
    ldap_authenticated boolean default false not null,
    last_login_at timestamptz,
    last_access_at timestamptz,
    role_admin boolean default false not null,
    role_settings boolean default true not null,
    role_stream boolean default true not null,
    role_jukebox boolean default false not null,
    role_download boolean default false not null,
    role_upload boolean default false not null,
    role_playlist boolean default false not null,
    role_cover_art boolean default false not null,
    role_comment boolean default false not null,
    role_podcast boolean default false not null,
    role_share boolean default false not null,
    role_video_conversion boolean default false not null,
    max_bit_rate bigint default 0 not null,
    created_at timestamptz not null,
    updated_at timestamptz not null,
    avatar_last_changed timestamptz
);
CREATE TABLE IF NOT EXISTS user_props(
    user_id varchar not null references "user"(id) on update cascade on delete cascade,
    key varchar not null,
    value varchar,
    constraint user_props_pk primary key(user_id, key)
);
CREATE TABLE IF NOT EXISTS user_api_key (
    id varchar(255) not null primary key,
    user_id varchar(255) not null references "user"(id) on delete cascade,
    name varchar(255) default '' not null,
    api_key_hash varchar(255) not null,
    created_at timestamptz not null,
    expires_at timestamptz,
    unique(api_key_hash)
);
CREATE TABLE IF NOT EXISTS user_library_access(
    user_id varchar(255) not null,
    library_id bigint not null,
    primary key (user_id, library_id),
    foreign key (user_id) references "user"(id) on delete cascade,
    foreign key (library_id) references library(id) on delete cascade
);
CREATE INDEX IF NOT EXISTS idx_user_auth ON "user"(lower(user_name), password);
CREATE INDEX IF NOT EXISTS idx_user_api_key_user ON user_api_key(user_id);
CREATE INDEX IF NOT EXISTS idx_user_api_key_hash ON user_api_key(api_key_hash);

-- 005 playlists
CREATE TABLE IF NOT EXISTS playlist(
    id varchar(255) not null primary key,
    owner_id varchar(255) not null references "user"(id) on update cascade on delete cascade,
    name varchar(255) default '' not null,
    comment text default '' not null,
    public bool default FALSE not null,
    path text default '' not null,
    sync bool default false not null,
    duration double precision default 0 not null,
    song_count bigint default 0 not null,
    size bigint default 0 not null,
    created_at timestamptz,
    updated_at timestamptz
);
CREATE TABLE IF NOT EXISTS playlist_tracks(
    id bigint default 0 not null,
    playlist_id varchar(255) not null references playlist(id) on update cascade on delete cascade,
    media_file_id varchar(255) not null references media_file(id) on delete cascade
);
CREATE INDEX IF NOT EXISTS idx_playlist_owner on playlist(owner_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_playlist_tracks_position on playlist_tracks(playlist_id, id);

-- 006 interactions
CREATE TABLE IF NOT EXISTS track_stats(
    user_id varchar(255) not null references "user"(id) on delete cascade,
    media_file_id varchar(255) not null references media_file(id) on delete cascade,
    play_count int default 0,
    play_date timestamptz,
    rating bigint default 0,
    starred bool default false not null,
    starred_at timestamptz,
    primary key (user_id, media_file_id)
);
CREATE TABLE IF NOT EXISTS album_stats(
    user_id varchar(255) not null references "user"(id) on delete cascade,
    album_id varchar(255) not null references album(id) on delete cascade,
    rating bigint default 0,
    starred bool default false not null,
    starred_at timestamptz,
    primary key (user_id, album_id)
);
CREATE TABLE IF NOT EXISTS artist_stats(
    user_id varchar(255) not null references "user"(id) on delete cascade,
    artist_id varchar(255) not null references artist(id) on delete cascade,
    rating bigint default 0,
    starred bool default false not null,
    starred_at timestamptz,
    primary key (user_id, artist_id)
);
CREATE TABLE IF NOT EXISTS scrobbles (
    user_id varchar(255) not null references "user"(id) on delete cascade,
    media_file_id varchar(255) not null references media_file(id) on delete cascade,
    submission_time bigint not null
);
CREATE TABLE IF NOT EXISTS bookmark (
    user_id varchar(255) not null references "user"(id) on delete cascade,
    media_file_id varchar(255) not null references media_file(id) on delete cascade,
    position double precision default 0 not null,
    comment text default '' not null,
    created_at timestamptz default current_timestamp not null,
    updated_at timestamptz default current_timestamp not null,
    primary key (user_id, media_file_id)
);
CREATE TABLE IF NOT EXISTS chat_message (
    id bigserial primary key,
    user_id varchar(255) not null references "user"(id) on delete cascade,
    time bigint not null,
    message text not null
);
CREATE TABLE IF NOT EXISTS share (
    id varchar(255) not null primary key,
    user_id varchar(255) not null references "user"(id) on delete cascade,
    description text default '' not null,
    password varchar(64) default '' not null,
    visit_count bigint default 0 not null,
    expires timestamptz,
    last_visited timestamptz,
    created_at timestamptz default current_timestamp not null
);
CREATE TABLE IF NOT EXISTS share_file (
    share_id varchar(255) not null references share(id) on delete cascade,
    media_file_id varchar(255) not null references media_file(id) on delete cascade,
    primary key (share_id, media_file_id)
);
CREATE INDEX IF NOT EXISTS idx_track_stats_starred on track_stats(user_id, starred);
CREATE INDEX IF NOT EXISTS idx_track_stats_played on track_stats(user_id, play_date);
CREATE INDEX IF NOT EXISTS idx_scrobbles_time ON scrobbles (submission_time);
CREATE INDEX IF NOT EXISTS idx_chat_time ON chat_message(time);

DO $$
BEGIN
    CREATE EXTENSION IF NOT EXISTS pg_trgm;
EXCEPTION WHEN OTHERS THEN
    NULL;
END $$;

DO $$
BEGIN
    CREATE EXTENSION IF NOT EXISTS unaccent;
EXCEPTION WHEN OTHERS THEN
    NULL;
END $$;

CREATE OR REPLACE FUNCTION onzoku_unaccent(text) RETURNS text
    LANGUAGE plpgsql IMMUTABLE PARALLEL SAFE AS $$
BEGIN
    RETURN unaccent($1);
EXCEPTION WHEN undefined_function THEN
    RETURN $1;
END $$;

CREATE TABLE IF NOT EXISTS search_index (
    item_id text not null,
    item_type text not null,
    text_content text not null,
    tv tsvector,
    constraint search_index_pk unique (item_id, item_type)
);
CREATE INDEX IF NOT EXISTS idx_search_tv ON search_index USING gin (tv);
CREATE INDEX IF NOT EXISTS idx_search_item_type ON search_index (item_type);

CREATE OR REPLACE FUNCTION fts_sync_artist() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO search_index(item_id, item_type, text_content, tv)
    VALUES (NEW.id, 'artist', COALESCE(NEW.name, '') || ' ' || COALESCE(NEW.biography, ''),
            setweight(to_tsvector('simple', onzoku_unaccent(COALESCE(NEW.name, ''))), 'A') ||
            setweight(to_tsvector('simple', onzoku_unaccent(COALESCE(NEW.biography, ''))), 'C'))
    ON CONFLICT (item_id, item_type) DO UPDATE
        SET text_content = EXCLUDED.text_content,
            tv = EXCLUDED.tv;
    RETURN NEW;
END $$;
CREATE OR REPLACE TRIGGER trg_search_artist AFTER INSERT OR UPDATE OF name, biography ON artist
    FOR EACH ROW EXECUTE FUNCTION fts_sync_artist();
CREATE OR REPLACE FUNCTION fts_del_artist() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM search_index WHERE item_id = OLD.id AND item_type = 'artist';
    RETURN OLD;
END $$;
CREATE OR REPLACE TRIGGER trg_search_artist_del AFTER DELETE ON artist
    FOR EACH ROW EXECUTE FUNCTION fts_del_artist();

CREATE OR REPLACE FUNCTION fts_sync_album() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO search_index(item_id, item_type, text_content, tv)
    VALUES (NEW.id, 'album', COALESCE(NEW.name, '') || ' ' || COALESCE(NEW.album_artist, '') || ' ' || COALESCE(NEW.description, ''),
            setweight(to_tsvector('simple', onzoku_unaccent(COALESCE(NEW.name, ''))), 'A') ||
            setweight(to_tsvector('simple', onzoku_unaccent(COALESCE(NEW.album_artist, ''))), 'B') ||
            setweight(to_tsvector('simple', onzoku_unaccent(COALESCE(NEW.description, ''))), 'C'))
    ON CONFLICT (item_id, item_type) DO UPDATE
        SET text_content = EXCLUDED.text_content,
            tv = EXCLUDED.tv;
    RETURN NEW;
END $$;
CREATE OR REPLACE TRIGGER trg_search_album AFTER INSERT OR UPDATE OF name, album_artist, description ON album
    FOR EACH ROW EXECUTE FUNCTION fts_sync_album();
CREATE OR REPLACE FUNCTION fts_del_album() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM search_index WHERE item_id = OLD.id AND item_type = 'album';
    RETURN OLD;
END $$;
CREATE OR REPLACE TRIGGER trg_search_album_del AFTER DELETE ON album
    FOR EACH ROW EXECUTE FUNCTION fts_del_album();

CREATE OR REPLACE FUNCTION fts_sync_track() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO search_index(item_id, item_type, text_content, tv)
    VALUES (NEW.id, 'track', COALESCE(NEW.title, '') || ' ' || COALESCE(NEW.artist, '') || ' ' || COALESCE(NEW.album, '') || ' ' || COALESCE(NEW.genre, ''),
            setweight(to_tsvector('simple', onzoku_unaccent(COALESCE(NEW.title, ''))), 'A') ||
            setweight(to_tsvector('simple', onzoku_unaccent(COALESCE(NEW.artist, '') || ' ' || COALESCE(NEW.album, ''))), 'B') ||
            setweight(to_tsvector('simple', onzoku_unaccent(COALESCE(NEW.genre, ''))), 'C'))
    ON CONFLICT (item_id, item_type) DO UPDATE
        SET text_content = EXCLUDED.text_content,
            tv = EXCLUDED.tv;
    RETURN NEW;
END $$;
CREATE OR REPLACE TRIGGER trg_search_track AFTER INSERT OR UPDATE OF title, artist, album, genre ON media_file
    FOR EACH ROW EXECUTE FUNCTION fts_sync_track();
CREATE OR REPLACE FUNCTION fts_del_track() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM search_index WHERE item_id = OLD.id AND item_type = 'track';
    RETURN OLD;
END $$;
CREATE OR REPLACE TRIGGER trg_search_track_del AFTER DELETE ON media_file
    FOR EACH ROW EXECUTE FUNCTION fts_del_track();

-- 008 extras
CREATE TABLE IF NOT EXISTS internet_radio (
    id varchar(255) not null primary key,
    name varchar(255) default '' not null,
    stream_url text default '' not null,
    homepage_url text default '' not null,
    cover_art text default '' not null,
    created_at timestamptz default current_timestamp not null,
    updated_at timestamptz default current_timestamp not null
);
CREATE TABLE IF NOT EXISTS podcast_channel (
    id varchar(255) not null primary key,
    url text not null unique,
    title varchar(255) default '' not null,
    description text default '' not null,
    cover_art text default '' not null,
    original_image_url text default '' not null,
    status varchar(50) default 'new' not null,
    error_message text default '' not null,
    added_at timestamptz default current_timestamp not null,
    updated_at timestamptz default current_timestamp not null
);
CREATE TABLE IF NOT EXISTS podcast_episode (
    id varchar(255) not null primary key,
    channel_id varchar(255) not null references podcast_channel(id) on delete cascade,
    media_file_id varchar(255) references media_file(id) on delete set null,
    stream_id varchar(255) default '' not null,
    title varchar(255) default '' not null,
    description text default '' not null,
    publish_date timestamptz,
    status varchar(50) default 'new' not null,
    duration bigint default 0 not null,
    file_size bigint default 0 not null,
    created_at timestamptz default current_timestamp not null,
    enclosure text default '' not null
);
CREATE INDEX IF NOT EXISTS idx_podcast_channel on podcast_episode(channel_id);

-- 009 scanner
CREATE TABLE IF NOT EXISTS scan_file (
    id bigserial primary key,
    path text not null unique,
    type text not null,
    mtime bigint not null,
    size bigint not null,
    media_file_id varchar default '' not null,
    hash text default '' not null
);
CREATE INDEX IF NOT EXISTS idx_scan_file_media ON scan_file (media_file_id);
CREATE TABLE IF NOT EXISTS scan (
    id bigserial primary key,
    started_at timestamptz not null,
    finished_at timestamptz,
    status text not null,
    phase text not null default '',
    total bigint not null default 0,
    processed bigint not null default 0,
    errors_json jsonb not null default '[]',
    library_id bigint not null default 0
);
ALTER TABLE scan_file ADD COLUMN IF NOT EXISTS hash text default '' not null;
ALTER TABLE scan ADD COLUMN IF NOT EXISTS library_id bigint not null default 0;
ALTER TABLE album ADD COLUMN IF NOT EXISTS cover_source varchar default '' not null;
ALTER TABLE media_file ADD COLUMN IF NOT EXISTS mbz_album_release_id varchar default '' not null;
ALTER TABLE share ADD COLUMN IF NOT EXISTS password varchar(64) default '' not null;
ALTER TABLE podcast_episode ADD COLUMN IF NOT EXISTS enclosure text default '' not null;
ALTER TABLE media_file ADD COLUMN IF NOT EXISTS groupings_json jsonb default '[]' not null;
ALTER TABLE media_file ADD COLUMN IF NOT EXISTS work varchar(255) default '' not null;
ALTER TABLE media_file ADD COLUMN IF NOT EXISTS mbz_work_id varchar default '' not null;
ALTER TABLE media_file ADD COLUMN IF NOT EXISTS movement_name varchar(255) default '' not null;
ALTER TABLE media_file ADD COLUMN IF NOT EXISTS movement_number bigint default 0 not null;
ALTER TABLE media_file ADD COLUMN IF NOT EXISTS movement_count bigint default 0 not null;
ALTER TABLE media_file ADD COLUMN IF NOT EXISTS disc_subtitle varchar(255) default '' not null;
ALTER TABLE media_file ADD COLUMN IF NOT EXISTS disc_art_path text default '' not null;
ALTER TABLE media_file ADD COLUMN IF NOT EXISTS disambiguation varchar(255) default '' not null;
ALTER TABLE artist ADD COLUMN IF NOT EXISTS disambiguation varchar default '' not null;
ALTER TABLE internet_radio ADD COLUMN IF NOT EXISTS cover_art text default '' not null;
ALTER TABLE library ADD COLUMN IF NOT EXISTS user_id varchar default '' not null;

CREATE TABLE IF NOT EXISTS transcode_profile (
    id text primary key,
    format text not null,
    bit_rate integer not null,
    enabled boolean not null default TRUE,
    builtin boolean not null default TRUE
);
CREATE TABLE IF NOT EXISTS transcode_pref (
    user_id varchar not null references "user"(id) on delete cascade,
    client text not null default '',
    format text not null,
    bit_rate integer not null,
    primary key (user_id, client)
);
INSERT INTO transcode_profile (id, format, bit_rate, enabled, builtin) VALUES
    ('opus-96',   'opus', 96,  TRUE, TRUE),
    ('opus-128',  'opus', 128, TRUE, TRUE),
    ('opus-160',  'opus', 160, TRUE, TRUE),
    ('aac-96',    'aac',   96, TRUE, TRUE),
    ('aac-128',   'aac',  128, TRUE, TRUE),
    ('aac-160',   'aac',  160, TRUE, TRUE),
    ('mp3-128',   'mp3',  128, TRUE, TRUE),
    ('mp3-192',   'mp3',  192, TRUE, TRUE),
    ('mp3-320',   'mp3',  320, TRUE, TRUE),
    ('flac-copy', 'flac',   0, TRUE, TRUE),
    ('ogg-128',   'ogg',  128, TRUE, TRUE)
ON CONFLICT (id) DO UPDATE SET
    format = EXCLUDED.format,
    bit_rate = EXCLUDED.bit_rate,
    builtin = EXCLUDED.builtin;

CREATE TABLE IF NOT EXISTS user_listenbrainz (
    user_id varchar(255) not null primary key references "user"(id) on delete cascade,
    token varchar(255) not null,
    username varchar(255) not null default '',
    linked_at timestamptz default current_timestamp not null
);
CREATE TABLE IF NOT EXISTS scrobble_outbox (
    id bigserial primary key,
    user_id varchar(255) not null references "user"(id) on delete cascade,
    track_id varchar(255) not null references media_file(id) on delete cascade,
    service varchar(16) not null,
    kind varchar(16) not null,
    attempts integer not null default 0,
    event_time timestamptz default current_timestamp not null,
    next_attempt_at timestamptz default current_timestamp not null,
    created_at timestamptz default current_timestamp not null
);
CREATE INDEX IF NOT EXISTS idx_outbox_due ON scrobble_outbox (next_attempt_at);
DELETE FROM scrobble_outbox WHERE service = 'lastfm';

CREATE TABLE IF NOT EXISTS audio_muse_link (
    id integer primary key check (id = 1),
    url text not null,
    api_token varchar(255) not null default '',
    linked_at timestamptz default current_timestamp not null
);

DROP TABLE IF EXISTS user_lastfm, lastfm_quota, lastfm_sync, lastfm_sync_track, lastfm_artist_info, lastfm_album_info CASCADE;

CREATE TABLE IF NOT EXISTS cover_share (
    cover_id varchar(255) not null primary key,
    token varchar(64) not null unique,
    user_id varchar(255) not null references "user"(id) on delete cascade,
    created_at timestamptz default current_timestamp not null
);

CREATE TABLE IF NOT EXISTS listenbrainz_sync (
    user_id varchar(255) not null primary key references "user"(id) on delete cascade,
    next_offset integer not null default 0,
    total integer not null default 0,
    syncing integer not null default 0,
    first_synced_at timestamptz,
    last_synced_at timestamptz
);
CREATE TABLE IF NOT EXISTS listenbrainz_sync_track (
    user_id varchar(255) not null references "user"(id) on delete cascade,
    track_id varchar(255) not null references media_file(id) on delete cascade,
    synced_at timestamptz default current_timestamp not null,
    primary key (user_id, track_id)
);

CREATE TABLE IF NOT EXISTS mb_artist_info (
    artist_id varchar(255) not null primary key references artist(id) on delete cascade,
    status varchar(16) not null,
    updated_at timestamptz default current_timestamp not null
);
CREATE TABLE IF NOT EXISTS mb_album_info (
    album_id varchar(255) not null primary key references album(id) on delete cascade,
    status varchar(16) not null,
    updated_at timestamptz default current_timestamp not null
);

ALTER TABLE album ADD COLUMN IF NOT EXISTS external_url text default '' not null;

ALTER TABLE media_file ADD COLUMN IF NOT EXISTS release_date varchar(10) default '' not null;
ALTER TABLE media_file ADD COLUMN IF NOT EXISTS original_release_date varchar(10) default '' not null;
ALTER TABLE media_file ADD COLUMN IF NOT EXISTS version varchar(255) default '' not null;
ALTER TABLE media_file ADD COLUMN IF NOT EXISTS mbz_release_group_id varchar(255) default '' not null;
ALTER TABLE media_file ADD COLUMN IF NOT EXISTS label varchar(255) default '' not null;
ALTER TABLE media_file ADD COLUMN IF NOT EXISTS release_type varchar(255) default '' not null;

ALTER TABLE album ADD COLUMN IF NOT EXISTS enriched_release_type varchar(50) default '' not null;
ALTER TABLE album ADD COLUMN IF NOT EXISTS enriched_release_type_source varchar(32) default '' not null;

CREATE TABLE IF NOT EXISTS play_queue (
    user_id varchar(255) not null primary key references "user"(id) on delete cascade,
    current_id varchar(255) not null default '',
    current_index integer not null default 0,
    position_ms bigint not null default 0,
    changed_by varchar(255) not null default '',
    entry_ids_json text not null default '[]',
    changed_at timestamptz default current_timestamp not null
);

-- 024 perf indexes
CREATE INDEX IF NOT EXISTS idx_media_file_library_id ON media_file(library_id);
CREATE INDEX IF NOT EXISTS idx_media_file_folder_id ON media_file(folder_id);
CREATE INDEX IF NOT EXISTS idx_media_file_artist ON media_file(artist);
CREATE INDEX IF NOT EXISTS idx_media_file_year ON media_file(year);
CREATE INDEX IF NOT EXISTS idx_media_file_mbz_recording_id ON media_file(mbz_recording_id);
CREATE INDEX IF NOT EXISTS idx_media_file_artists_media_file_id ON media_file_artists(media_file_id);
CREATE INDEX IF NOT EXISTS idx_album_library_id ON album(library_id);
CREATE INDEX IF NOT EXISTS idx_album_library_created_at ON album(library_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_album_artists_artist_id ON album_artists(artist_id);
CREATE INDEX IF NOT EXISTS idx_library_artist_artist_id ON library_artist(artist_id);
CREATE INDEX IF NOT EXISTS idx_playlist_tracks_media_file_id ON playlist_tracks(media_file_id);
CREATE INDEX IF NOT EXISTS idx_track_stats_user_plays ON track_stats(user_id, play_count DESC, play_date DESC);
CREATE INDEX IF NOT EXISTS idx_scrobbles_user_time ON scrobbles(user_id, submission_time);

-- 025 smart playlists
CREATE TABLE IF NOT EXISTS smart_playlists (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    comment TEXT NOT NULL DEFAULT '',
    public BOOLEAN NOT NULL DEFAULT FALSE,
    rules_json TEXT NOT NULL,
    sort_by TEXT NOT NULL DEFAULT 'recently_added',
    max_items INTEGER NOT NULL DEFAULT 100,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_smart_playlists_user ON smart_playlists(user_id);

-- 026 perf indexes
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

-- 027 sonic embeddings
CREATE TABLE IF NOT EXISTS sonic_embedding (
    media_file_id TEXT PRIMARY KEY REFERENCES media_file(id) ON DELETE CASCADE,
    embedding     BYTEA NOT NULL,
    dims          INTEGER NOT NULL,
    mood          TEXT NOT NULL DEFAULT '',
    energy        DOUBLE PRECISION NOT NULL DEFAULT 0,
    brightness    DOUBLE PRECISION NOT NULL DEFAULT 0,
    bpm           DOUBLE PRECISION NOT NULL DEFAULT 0,
    analyzed_at   TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- 028 wave 2b ecosystem features
CREATE TABLE IF NOT EXISTS webhooks (
    id TEXT PRIMARY KEY,
    url TEXT NOT NULL,
    secret TEXT NOT NULL DEFAULT '',
    events TEXT NOT NULL DEFAULT '[]',
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

ALTER TABLE playlist ADD COLUMN IF NOT EXISTS source_path TEXT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_playlist_source_path
    ON playlist(source_path) WHERE source_path IS NOT NULL;

CREATE TABLE IF NOT EXISTS playlist_allowed_user (
    playlist_id VARCHAR(255) NOT NULL REFERENCES playlist(id) ON DELETE CASCADE,
    user_id VARCHAR(255) NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
    PRIMARY KEY (playlist_id, user_id)
);
CREATE INDEX IF NOT EXISTS idx_playlist_allowed_user_user
    ON playlist_allowed_user(user_id);

CREATE TABLE IF NOT EXISTS media_chapters (
    media_file_id VARCHAR(255) NOT NULL REFERENCES media_file(id) ON DELETE CASCADE,
    chapter_index INTEGER NOT NULL,
    start_ms BIGINT NOT NULL DEFAULT 0,
    end_ms BIGINT NOT NULL DEFAULT 0,
    title TEXT NOT NULL DEFAULT '',
    artist TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL DEFAULT 'embedded',
    PRIMARY KEY (media_file_id, chapter_index)
);
CREATE INDEX IF NOT EXISTS idx_media_chapters_media
    ON media_chapters(media_file_id);

-- 029 composite index for per-user per-track scrobble history queries
CREATE INDEX IF NOT EXISTS idx_scrobbles_user_track_time
    ON scrobbles(user_id, media_file_id, submission_time DESC);

-- 030 trigram GIN indexes (pg_trgm) for fast substring search on search_index and entity names
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'pg_trgm') THEN
        CREATE INDEX IF NOT EXISTS idx_search_index_text_trgm
            ON search_index USING gin (LOWER(text_content) gin_trgm_ops);
        CREATE INDEX IF NOT EXISTS idx_artist_name_trgm
            ON artist USING gin (LOWER(name) gin_trgm_ops);
        CREATE INDEX IF NOT EXISTS idx_album_name_trgm
            ON album USING gin (LOWER(name) gin_trgm_ops);
        CREATE INDEX IF NOT EXISTS idx_media_file_title_trgm
            ON media_file USING gin (LOWER(title) gin_trgm_ops);
    END IF;
END $$;

-- 032 API key scopes, display prefix, and last-used telemetry
ALTER TABLE user_api_key ADD COLUMN IF NOT EXISTS scopes TEXT NOT NULL DEFAULT '*';
ALTER TABLE user_api_key ADD COLUMN IF NOT EXISTS key_prefix TEXT NOT NULL DEFAULT '';
ALTER TABLE user_api_key ADD COLUMN IF NOT EXISTS last_used_at TIMESTAMPTZ;
ALTER TABLE user_api_key ADD COLUMN IF NOT EXISTS last_used_ip TEXT NOT NULL DEFAULT '';

-- 031 Multi-target ListenBrainz-compatible scrobbling endpoints per user (Maloja, Koito, self-hosted LB, etc.)
CREATE TABLE IF NOT EXISTS user_scrobble_targets (
    id TEXT PRIMARY KEY,
    user_id VARCHAR(255) NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
    name TEXT NOT NULL DEFAULT '',
    base_url TEXT NOT NULL,
    token TEXT NOT NULL,
    username TEXT NOT NULL DEFAULT '',
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    scrobble_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    now_playing_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    love_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_user_scrobble_targets_user
    ON user_scrobble_targets(user_id);

DO $$
BEGIN
    ALTER TABLE scrobble_outbox ALTER COLUMN service TYPE VARCHAR(128);
EXCEPTION WHEN OTHERS THEN
    NULL;
END $$;

-- 033 Collaborative playlists (viewer/editor roles) & per-user shared smart playlists
ALTER TABLE playlist_allowed_user ADD COLUMN IF NOT EXISTS role VARCHAR(32) NOT NULL DEFAULT 'viewer';

CREATE TABLE IF NOT EXISTS smart_playlist_allowed_user (
    smart_playlist_id VARCHAR(255) NOT NULL REFERENCES smart_playlists(id) ON DELETE CASCADE,
    user_id VARCHAR(255) NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
    role VARCHAR(32) NOT NULL DEFAULT 'viewer',
    PRIMARY KEY (smart_playlist_id, user_id)
);

CREATE INDEX IF NOT EXISTS idx_smart_playlist_allowed_user_user
    ON smart_playlist_allowed_user(user_id);
