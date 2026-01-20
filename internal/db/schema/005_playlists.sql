-- Playlists structure

-- Table for playlists
CREATE TABLE playlist(
    -- Identification
    id varchar(255) not null primary key,
    owner_id varchar(255) not null references user(id) on update cascade on delete cascade,

    -- Metadata
    name varchar(255) collate NOCASE default '' not null,
    comment varchar(255) default '' not null,
    public bool default FALSE not null,
    path string default '' not null,
    sync bool default false not null,

    -- Info
    duration real default 0 not null,
    song_count integer default 0 not null,
    size integer default 0 not null,

    -- Dates
    created_at datetime,
    updated_at datetime
);

-- Keep track of tracks in a playlist
CREATE TABLE playlist_tracks(
    id integer default 0 not null,
    playlist_id varchar(255) not null references playlist(id) on update cascade on delete cascade,
    media_file_id varchar(255) not null references media_file(id) on delete cascade
);

-- Indexes
CREATE INDEX idx_playlist_owner on playlist(owner_id);
CREATE UNIQUE INDEX idx_playlist_tracks_position on playlist_tracks(playlist_id, id);