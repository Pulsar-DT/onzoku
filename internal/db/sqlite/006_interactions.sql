CREATE TABLE track_stats(
    user_id varchar(255) not null references user(id) on delete cascade,
    media_file_id varchar(255) not null references media_file(id) on delete cascade,

    play_count int default 0,
    play_date datetime,
    rating integer default 0,
    starred bool default false not null,
    starred_at datetime,

    primary key (user_id, media_file_id)
);

CREATE TABLE album_stats(
    user_id varchar(255) not null references user(id) on delete cascade,
    album_id varchar(255) not null references album(id) on delete cascade,

    rating integer default 0,
    starred bool default false not null,
    starred_at datetime,

    primary key (user_id, album_id)
);

CREATE TABLE artist_stats(
    user_id varchar(255) not null references user(id) on delete cascade,
    artist_id varchar(255) not null references artist(id) on delete cascade,

    rating integer default 0,
    starred bool default false not null,
    starred_at datetime,

    primary key (user_id, artist_id)
);

CREATE TABLE scrobbles (
    user_id varchar(255) not null references user(id) on delete cascade,
    media_file_id varchar(255) not null references media_file(id) on delete cascade,
    submission_time integer not null
);

CREATE TABLE bookmark (
    user_id varchar(255) not null references user(id) on delete cascade,
    media_file_id varchar(255) not null references media_file(id) on delete cascade,

    position real default 0 not null,
    comment varchar(255) default '' not null,

    created_at datetime default current_timestamp not null,
    updated_at datetime default current_timestamp not null,

    primary key (user_id, media_file_id)
);

CREATE TABLE chat_message (
    id integer primary key autoincrement,
    user_id varchar(255) not null references user(id) on delete cascade,

    time integer not null,
    message text not null
);

CREATE TABLE share (
    id varchar(255) not null primary key,
    user_id varchar(255) not null references user(id) on delete cascade,

    description varchar(255) default '' not null,
    visit_count integer default 0 not null,

    expires datetime,
    last_visited datetime,
    created_at datetime default current_timestamp not null
);

CREATE TABLE share_file (
    share_id varchar(255) not null references share(id) on delete cascade,
    media_file_id varchar(255) not null references media_file(id) on delete cascade,

    primary key (share_id, media_file_id)
);

CREATE INDEX idx_track_stats_starred on track_stats(user_id, starred);
CREATE INDEX idx_track_stats_played on track_stats(user_id, play_date);
CREATE INDEX idx_scrobbles_time ON scrobbles (submission_time);
CREATE INDEX idx_chat_time ON chat_message(time)