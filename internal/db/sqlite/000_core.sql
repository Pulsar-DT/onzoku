CREATE TABLE library (
    id integer primary key autoincrement,
    name text not null unique,
    path text not null unique,

    last_scan_at datetime default '0000-00-00 00:00:00' not null,
    full_scan_in_progress boolean default false not null,

    total_songs integer default 0 not null,
    total_albums integer default 0 not null,
    total_artists integer default 0 not null,
    total_size integer default 0 not null,
    total_duration real default 0,

    created_at datetime default current_timestamp not null,
    updated_at datetime default current_timestamp not null
);

INSERT INTO library(id, name, path) VALUES(1, 'Music Library', '/music');

CREATE TABLE folder (
    id varchar not null primary key,
    library_id integer not null references library(id) on delete cascade,
    parent_id varchar default '' not null,
    name varchar default '' not null,

    num_audio_files integer default 0 not null,
    modified_at datetime default current_timestamp not null,
    created_at datetime default current_timestamp not null
);

CREATE INDEX idx_folder_parent on folder(parent_id);
CREATE INDEX idx_folder_library on folder(library_id);