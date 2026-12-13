CREATE TABLE internet_radio (
    id varchar(255) not null primary key,
    name varchar(255) default '' not null,
    stream_url varchar(255) default '' not null,
    homepage_url varchar(255) default '' not null,

    created_at datetime default current_timestamp not null,
    updated_at datetime default current_timestamp not null
);

CREATE TABLE podcast_channel (
    id varchar(255) not null primary key,

    url varchar(255) not null unique,
    title varchar(255) default '' not null,
    description text default '' not null,
    cover_art varchar(255) default '' not null,
    original_image_url varchar(255) default '' not null,

    status varchar(50) default 'new' not null, -- new, downloading, completed, error
    error_message text default '' not null,

    added_at datetime default current_timestamp not null,
    updated_at datetime default current_timestamp not null
);

CREATE TABLE podcast_episode (
    id varchar(255) not null primary key,
    channel_id varchar(255) not null references podcast_channel(id) on delete cascade,

    media_file_id varchar(255) references media_file(id) on delete set null,

    stream_id varchar(255) default '' not null,
    title varchar(255) default '' not null,
    description text default '' not null,
    publish_date datetime,
    status varchar(50) default 'new' not null, -- new, downloading, completed, skipped, error

    duration integer default 0 not null,
    file_size integer default 0 not null,

    created_at datetime default current_timestamp not null
);

CREATE INDEX idx_podcast_channel on podcast_episode(channel_id)