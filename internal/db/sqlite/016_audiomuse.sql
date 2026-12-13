CREATE TABLE audio_muse_link (
    id integer primary key check (id = 1),
    url varchar(512) not null,
    api_token varchar(255) not null default '',
    linked_at datetime default current_timestamp not null
);
