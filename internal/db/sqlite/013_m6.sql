ALTER TABLE share ADD COLUMN password varchar(64) default '' not null;
ALTER TABLE podcast_episode ADD COLUMN enclosure varchar(512) default '' not null;
