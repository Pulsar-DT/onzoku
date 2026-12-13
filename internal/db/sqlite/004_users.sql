CREATE TABLE user (
    id varchar(255) not null primary key,
    user_name varchar(255) default '' not null unique,
    name varchar(255) collate NOCASE default '' not null,
    email varchar(255) default '' not null,

    password varchar(255) default '' not null,

    ldap_authenticated boolean default false not null,
    last_login_at datetime,
    last_access_at datetime,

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

    max_bit_rate integer default 0 not null,

    created_at datetime not null,
    updated_at datetime not null,
    avatar_last_changed datetime
);

CREATE TABLE user_props(
    user_id varchar not null references user(id) on update cascade on delete cascade,
    key varchar not null,
    value varchar,
    constraint user_props_pk primary key(user_id, key)
);

CREATE TABLE user_api_key (
    id varchar(255) not null primary key,
    user_id varchar(255) not null references user(id) on delete cascade,
    name varchar(255) default '' not null,
    api_key_hash varchar(255) not null,
    created_at datetime not null,
    expires_at datetime,

    unique(api_key_hash)
);

CREATE TABLE user_library_access(
    user_id varchar(255) not null,
    library_id integer not null,

    primary key (user_id, library_id),

    foreign key (user_id) references user(id) on delete cascade,
    foreign key (library_id) references library(id) on delete cascade
);

CREATE INDEX idx_user_auth ON user(user_name collate NOCASE, password);
CREATE INDEX idx_user_api_key_user ON user_api_key(user_id);
CREATE INDEX idx_user_api_key_hash ON user_api_key(api_key_hash);