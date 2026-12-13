ALTER TABLE media_file ADD COLUMN release_date varchar(10) default '' not null;
ALTER TABLE media_file ADD COLUMN original_release_date varchar(10) default '' not null;
ALTER TABLE media_file ADD COLUMN version varchar(255) default '' not null;
ALTER TABLE media_file ADD COLUMN mbz_release_group_id varchar(255) default '' not null;
ALTER TABLE media_file ADD COLUMN label varchar(255) default '' not null;
ALTER TABLE media_file ADD COLUMN release_type varchar(255) default '' not null;
