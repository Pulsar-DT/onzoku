DELETE FROM scrobble_outbox WHERE service = 'lastfm';

DROP TABLE IF EXISTS user_lastfm;
DROP TABLE IF EXISTS lastfm_quota;
DROP TABLE IF EXISTS lastfm_sync;
DROP TABLE IF EXISTS lastfm_sync_track;
DROP TABLE IF EXISTS lastfm_artist_info;
DROP TABLE IF EXISTS lastfm_album_info;

CREATE TABLE IF NOT EXISTS cover_share (
    cover_id varchar(255) not null primary key,
    token varchar(64) not null unique,
    user_id varchar(255) not null references user(id) on delete cascade,
    created_at datetime default current_timestamp not null
);

CREATE TABLE IF NOT EXISTS listenbrainz_sync (
    user_id varchar(255) not null primary key references user(id) on delete cascade,
    next_offset integer not null default 0,
    total integer not null default 0,
    syncing integer not null default 0,
    first_synced_at datetime,
    last_synced_at datetime
);

CREATE TABLE IF NOT EXISTS listenbrainz_sync_track (
    user_id varchar(255) not null references user(id) on delete cascade,
    track_id varchar(255) not null references media_file(id) on delete cascade,
    synced_at datetime default current_timestamp not null,
    primary key (user_id, track_id)
);

CREATE TABLE IF NOT EXISTS mb_artist_info (
    artist_id varchar(255) not null primary key references artist(id) on delete cascade,
    status varchar(16) not null,
    updated_at datetime not null
);

CREATE TABLE IF NOT EXISTS mb_album_info (
    album_id varchar(255) not null primary key references album(id) on delete cascade,
    status varchar(16) not null,
    updated_at datetime not null
);
