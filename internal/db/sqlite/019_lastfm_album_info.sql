CREATE TABLE lastfm_album_info (
    album_id varchar(255) not null primary key references album(id) on delete cascade,
    status varchar(16) not null,
    updated_at datetime not null
);

ALTER TABLE album ADD COLUMN external_url varchar(255) DEFAULT '' not null;
