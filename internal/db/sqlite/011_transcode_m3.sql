CREATE TABLE IF NOT EXISTS transcode_profile (
    id text primary key,
    format text not null,
    bit_rate integer not null,
    enabled integer not null default 1,
    builtin integer not null default 1
);

CREATE TABLE IF NOT EXISTS transcode_pref (
    user_id varchar not null references user(id) on delete cascade,
    client text not null default '',
    format text not null,
    bit_rate integer not null,
    primary key (user_id, client)
);

INSERT INTO transcode_profile (id, format, bit_rate, enabled, builtin) VALUES
    ('opus-96',   'opus', 96,  1, 1),
    ('opus-128',  'opus', 128, 1, 1),
    ('opus-160',  'opus', 160, 1, 1),
    ('aac-96',    'aac',  96,  1, 1),
    ('aac-128',   'aac',  128, 1, 1),
    ('aac-160',   'aac',  160, 1, 1),
    ('mp3-128',   'mp3',  128, 1, 1),
    ('mp3-192',   'mp3',  192, 1, 1),
    ('mp3-320',   'mp3',  320, 1, 1),
    ('flac-copy', 'flac', 0,   1, 1),
    ('ogg-128',   'ogg',  128, 1, 1)
ON CONFLICT(id) DO UPDATE SET
    format = excluded.format,
    bit_rate = excluded.bit_rate,
    builtin = excluded.builtin;
