-- Tracks are very important probably

-- This represents a music file
CREATE TABLE media_file (
    -- Main identification
    id varchar(255) not null primary key,
    library_id integer references library(id),
    folder_id varchar default '' not null,

    -- Actual file info
    path varchar(255) default '' not null,
    embed_art_path varchar(255) default '' not null,
    size integer default 0 not null,
    suffix varchar(255) default '' not null,
    birth_time datetime default current_timestamp,

    -- Audio specs stuff
    duration real default 0 not null,
    bit_rate integer default 0 not null,
    sample_rate integer default 0 not null,
    channels integer default 0 not null,
    bit_depth integer default 0 not null,
    bpm integer default 0 not null,

    -- ReplayGain
    rg_album_gain real,
    rg_album_peak real,
    rg_track_gain real,
    rg_track_peak real,
    rg_base_gain real,
    rg_fallback_gain real,

    -- Tags
    title varchar(255) default '' not null,
    album varchar(255) default '' not null,
    artist varchar(255) default '' not null,
    artist_id varchar(255) NULL references artist(id) on delete set null,
    album_artist varchar(255) default '' not null,
    album_id varchar(255) NULL references album(id) on delete cascade,
    genre varchar(255) default '' not null,
    year integer default 0 not null,

    -- JSON Metadata Lists
    genres_json jsonb default '[]' not null,
    artists_json jsonb default '[]' not null, -- Cache of []ArtistID3
    album_artists_json jsonb default '[]' not null, -- Cache of []ArtistID3
    contributors_json jsonb default '[]' not null, -- Cache of []Contributor
    moods_json jsonb default '[]' not null,
    isrc_json jsonb default '[]' not null,

    -- Sequencing
    track_number integer default 0 not null,
    disc_number integer default 0 not null,

    -- Sorting
    order_title varchar collate NOCASE default '' not null,
    sort_title varchar collate NOCASE default '' not null,
    sort_name varchar collate NOCASE default '' not null, -- OpenSubsonic specific

    -- Extra stuff
    lyrics jsonb default '[]' not null,
    comment varchar default '' not null,
    mbz_recording_id varchar default '' not null,
    mbz_track_id varchar default '' not null,
    explicit_status varchar(50) default '' not null,

    -- Display overrides
    display_artist varchar(255) default '' not null,
    display_album_artist varchar(255) default '' not null,
    display_composer varchar(255) default '' not null,

    -- Date
    created_at datetime,
    updated_at datetime,
    played_at datetime
);

-- Indexes
CREATE INDEX idx_media_file_path_nocase on media_file (path collate NOCASE);
CREATE INDEX idx_media_file_album_id on media_file(album_id);
CREATE INDEX idx_media_file_artist_id on media_file(artist_id);
CREATE INDEX idx_media_file_genre on media_file(genre);
CREATE INDEX idx_media_file_sort_title on media_file(coalesce(nullif(sort_title,''), order_title) collate NOCASE);

-- For 'Featured' artists
CREATE TABLE media_file_artists(
    media_file_id varchar not null references media_file(id) on delete cascade,
    artist_id varchar not null references artist(id) on delete cascade,
    role varchar default '' not null,
    constraint artist_tracks_ux unique(artist_id, media_file_id, role)
);