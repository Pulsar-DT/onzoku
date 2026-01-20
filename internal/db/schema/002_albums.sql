-- Data for an album

-- Main table for albums
CREATE TABLE album (
    -- Identifications
    id varchar(255) not null primary key,
    library_id integer not null references library(id),

    -- Data
    name varchar(255) default '' not null,
    version varchar(255) default '' not null,
    mbz_album_id varchar default '' not null,
    mbz_release_group_id varchar default '' not null,

    -- Artist Data (Denormalized for quick API access)
    album_artist varchar(255) default '' not null,
    album_artist_id varchar(255) NULL references artist(id) on delete set null,
    artists_json jsonb default '[]' not null, -- Stores []ArtistID3
    display_artist varchar(255) default '' not null,

    -- Dates
    min_year int default 0 not null,
    max_year int default 0 not null,
    original_release_date varchar(10) default '' not null, -- YYYY-MM-DD
    release_date varchar(10) default '' not null,  -- YYYY-MM-DD
    created_at datetime,
    updated_at datetime,
    played_at datetime,

    -- Metadata
    embed_art_path varchar(255) default '' not null,
    compilation bool default FALSE not null,
    genre varchar(255) default '' not null,
    genres_json jsonb default '[]' not null, -- Stores []ItemGenre
    moods_json jsonb default '[]' not null, -- Stores []string
    record_labels_json jsonb default '[]' not null, -- Stores []RecordLabel
    release_types_json jsonb default '[]' not null, -- Stores []string
    description varchar(255) default '' not null,

    -- Images
    small_image_url varchar(255) default '' not null,
    medium_image_url varchar(255) default '' not null,
    large_image_url varchar(255) default '' not null,

    -- Stats
    song_count int default 0 not null,
    duration real default 0 not null,
    size integer default 0 not null,
    play_count integer default 0 not null,
    user_rating integer default 0 not null,

    -- Sorting & Extra
    order_album_name varchar collate NOCASE default '' not null,
    order_album_artist_name varchar collate NOCASE default '' not null,
    sort_album_name varchar collate NOCASE default '' not null,
    sort_album_artist_name varchar collate NOCASE default '' not null,

    explicit_status varchar(50) default '' not null,
    disc_titles_json jsonb default '[]' not null -- Stores []DiscTitle
);

-- Indexes
CREATE INDEX idx_album_name on album(name);
CREATE INDEX idx_album_artist_id on album(album_artist_id);
CREATE INDEX idx_album_sort on album(coalesce(nullif(sort_album_name,''), order_album_name) collate NOCASE);
CREATE INDEX idx_album_year on album(max_year);

-- Support multiple artists on an album
CREATE TABLE album_artists(
    album_id varchar not null references album(id) on delete cascade,
    artist_id varchar not null references artist(id) on delete cascade,
    role varchar default '' not null,
    constraint album_artists_pk unique (album_id, artist_id, role)
);