CREATE TABLE lastfm_sync (
    user_id varchar(255) not null primary key references user(id) on delete cascade,
    next_page integer not null default 0,
    total integer not null default 0,
    syncing integer not null default 0,
    first_synced_at datetime,
    last_synced_at datetime
);

CREATE TABLE lastfm_sync_track (
    user_id varchar(255) not null references user(id) on delete cascade,
    track_id varchar(255) not null references media_file(id) on delete cascade,
    synced_at datetime default current_timestamp not null,
    primary key (user_id, track_id)
);

CREATE TABLE lastfm_quota (
    sk varchar(255) not null primary key,
    day varchar(16) not null,
    used integer not null default 0
);
