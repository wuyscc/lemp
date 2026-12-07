-- Registry of panel-managed MariaDB/MySQL objects. Only objects listed here
-- can be dropped or modified through the panel. Passwords are never stored.
CREATE TABLE databases (
    id         INTEGER PRIMARY KEY,
    name       TEXT NOT NULL UNIQUE,
    charset    TEXT NOT NULL,
    collation  TEXT NOT NULL,
    created_at INTEGER NOT NULL
);

CREATE TABLE db_users (
    id         INTEGER PRIMARY KEY,
    name       TEXT NOT NULL UNIQUE,  -- one host per user name
    host       TEXT NOT NULL,         -- localhost | 127.0.0.1
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL       -- last password or grant change
);

CREATE TABLE db_grants (
    database_id INTEGER NOT NULL REFERENCES databases(id) ON DELETE CASCADE,
    user_id     INTEGER NOT NULL REFERENCES db_users(id) ON DELETE CASCADE,
    privileges  TEXT NOT NULL,        -- read_only | read_write | all
    PRIMARY KEY (database_id, user_id)
);
CREATE INDEX db_grants_user ON db_grants(user_id);
