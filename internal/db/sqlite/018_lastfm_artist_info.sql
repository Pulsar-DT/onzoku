CREATE TABLE lastfm_artist_info (
    artist_id varchar(255) not null primary key references artist(id) on delete cascade,
    status varchar(16) not null,
    updated_at datetime not null
);
