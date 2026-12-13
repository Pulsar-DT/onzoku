CREATE TABLE scan_file (
    id            integer primary key autoincrement,
    path          text not null unique,     -- absolute file path
    type          text not null,            -- 'audio' | 'art' | 'lrc' | 'other'
    mtime         integer not null,         -- unix seconds
    size          integer not null,
    media_file_id varchar default '' not null  -- set for parsed audio
);
CREATE INDEX idx_scan_file_media ON scan_file (media_file_id);

CREATE TABLE scan (
    id            integer primary key autoincrement,
    started_at    datetime not null,
    finished_at   datetime,
    status        text not null,            -- 'scanning' | 'complete' | 'interrupted'
    phase         text not null default '', -- 'walk' | 'parse' | 'done'
    total         integer not null default 0,
    processed     integer not null default 0,
    errors_json   jsonb not null default '[]'
);
