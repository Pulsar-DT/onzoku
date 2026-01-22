-- Interactions are done by users on the frontend

-- Stats for a track
CREATE TABLE track_stats(
    -- id's
    user_id varchar(255) not null references user(id) on delete cascade,
    media_file_id varchar(255) not null references media_file(id) on delete cascade,

    -- Stats
    play_count int default 0,
    play_date datetime,
    rating integer default 0,
    starred bool default false not null,
    starred_at datetime,

    -- Key
    primary key (user_id, media_file_id)
);

-- Stats for an album
CREATE TABLE album_stats(
    -- id's
    user_id varchar(255) not null references user(id) on delete cascade,
    album_id varchar(255) not null references album(id) on delete cascade,

    -- Stats
    rating integer default 0,
    starred bool default false not null,
    starred_at datetime,

    -- Key
    primary key (user_id, album_id)
);

-- Stats for an artist
CREATE TABLE artist_stats(
    -- id's
    user_id varchar(255) not null references user(id) on delete cascade,
    artist_id varchar(255) not null references artist(id) on delete cascade,

    -- Stats
    rating integer default 0,
    starred bool default false not null,
    starred_at datetime,

    -- Key
    primary key (user_id, artist_id)
);

-- Table for scrobbles
CREATE TABLE scrobbles (
    user_id varchar(255) not null references user(id) on delete cascade,
    media_file_id varchar(255) not null references media_file(id) on delete cascade,
    submission_time integer not null
);

-- To save a place somewhere
CREATE TABLE bookmark (
    -- id's
    user_id varchar(255) not null references user(id) on delete cascade,
    media_file_id varchar(255) not null references media_file(id) on delete cascade,

    -- Data
    position real default 0 not null,
    comment varchar(255) default '' not null,

    -- Dates
    created_at datetime default current_timestamp not null,
    updated_at datetime default current_timestamp not null,

    -- Key
    primary key (user_id, media_file_id)
);

-- Chat Messages
CREATE TABLE chat_message (
    -- id's
    id integer primary key autoincrement,
    user_id varchar(255) not null references user(id) on delete cascade,

    -- Data
    time integer not null,
    message text not null
);

-- Represents a media file share
CREATE TABLE share (
    -- id's
    id varchar(255) not null primary key,
    user_id varchar(255) not null references user(id) on delete cascade,

    -- Metadata
    description varchar(255) default '' not null,
    visit_count integer default 0 not null,

    -- Dates
    expires datetime,
    last_visited datetime,
    created_at datetime default current_timestamp not null
);

-- Share <-> Media File Link (For one link, but multiple files)
CREATE TABLE share_file (
    -- id's
    share_id varchar(255) not null references share(id) on delete cascade,
    media_file_id varchar(255) not null references media_file(id) on delete cascade,

    -- Key
    primary key (share_id, media_file_id)
);

-- Indexes
CREATE INDEX idx_track_stats_starred on track_stats(user_id, starred);
CREATE INDEX idx_track_stats_played on track_stats(user_id, play_date);
CREATE INDEX idx_scrobbles_time ON scrobbles (submission_time);
CREATE INDEX idx_chat_time ON chat_message(time)