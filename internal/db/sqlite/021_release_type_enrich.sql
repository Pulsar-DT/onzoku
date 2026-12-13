ALTER TABLE album ADD COLUMN enriched_release_type varchar(50) DEFAULT '' not null;
ALTER TABLE album ADD COLUMN enriched_release_type_source varchar(32) DEFAULT '' not null;
