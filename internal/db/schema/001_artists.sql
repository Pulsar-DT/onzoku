-- Data for artists

-- Main table for artists
CREATE TABLE artist (
    -- Primary stuff
    id varchar(255) not null primary key,
    name varchar(255) DEFAULT '' not null,

    -- Info and Media / Metadata
    full_text varchar(255) DEFAULT '',
    biography varchar(255) DEFAULT '' not null,
    small_image_url varchar(255) DEFAULT '' not null,
    medium_image_url varchar(255) DEFAULT '' not null,
    large_image_url varchar(255) DEFAULT '' not null,
    external_url varchar(255) DEFAULT '' not null,

    -- Sorting Data
    order_artist_name varchar collate NOCASE DEFAULT '' not null,
    sort_artist_name varchar collate NOCASE DEFAULT '' not null,

    -- Extra Metadata
    mbz_artist_id varchar DEFAULT '' not null,
    missing boolean DEFAULT false not null,
    similar_artists jsonb DEFAULT '[]' not null,

    -- Times
    external_info_updated_at datetime,
    created_at datetime,
    updated_at datetime
);

-- Indexes
CREATE INDEX idx_artist_name on artist (name);
CREATE INDEX idx_artist_sort on artist(coalesce(nullif(sort_artist_name,''), order_artist_name) collate NOCASE);
CREATE INDEX idx_artist_mbz on artist (mbz_artist_id);

-- Artist <-> Library Link
CREATE TABLE library_artist (
    library_id integer not null references library(id) on delete cascade,
    artist_id varchar not null references artist(id) on delete cascade,
    stats text DEFAULT '{}',
    constraint library_artist_ux unique (library_id, artist_id)
);