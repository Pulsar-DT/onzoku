CREATE TABLE user_lastfm (
    user_id varchar(255) not null primary key references user(id) on delete cascade,
    api_token varchar(255) not null,
    api_secret varchar(255) not null,
    username varchar(255) not null default '',
    linked_at datetime default current_timestamp not null
);

CREATE TABLE user_listenbrainz (
    user_id varchar(255) not null primary key references user(id) on delete cascade,
    token varchar(255) not null,
    username varchar(255) not null default '',
    linked_at datetime default current_timestamp not null
);

CREATE TABLE scrobble_outbox (
    id integer primary key autoincrement,
    user_id varchar(255) not null references user(id) on delete cascade,
    track_id varchar(255) not null references media_file(id) on delete cascade,
    service varchar(16) not null,  -- 'lastfm' | 'listenbrainz'
    kind varchar(16) not null,     -- 'scrobble' | 'love' | 'unlove'
    attempts integer not null default 0,
    event_time datetime default current_timestamp not null,
    next_attempt_at datetime default current_timestamp not null,
    created_at datetime default current_timestamp not null
);

CREATE INDEX idx_outbox_due ON scrobble_outbox (next_attempt_at);
