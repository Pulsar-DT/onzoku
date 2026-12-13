CREATE TABLE IF NOT EXISTS play_queue (
    user_id varchar(255) not null primary key references user(id) on delete cascade,
    current_id varchar(255) not null default '',
    current_index integer not null default 0,
    position_ms bigint not null default 0,
    changed_by varchar(255) not null default '',
    entry_ids_json text not null default '[]',
    changed_at datetime default current_timestamp not null
);
