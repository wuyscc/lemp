CREATE TABLE db_users_new (
    id         INTEGER PRIMARY KEY,
    name       TEXT NOT NULL,
    host       TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    UNIQUE (name, host)
);

INSERT INTO db_users_new (id, name, host, created_at, updated_at)
SELECT id, name, host, created_at, updated_at FROM db_users;

-- Move the child rows before dropping the old parent so foreign keys can stay enabled.
CREATE TABLE db_grants_new (
    database_id INTEGER NOT NULL REFERENCES databases(id) ON DELETE CASCADE,
    user_id     INTEGER NOT NULL REFERENCES db_users_new(id) ON DELETE CASCADE,
    privileges  TEXT NOT NULL,
    PRIMARY KEY (database_id, user_id)
);

INSERT INTO db_grants_new (database_id, user_id, privileges)
SELECT database_id, user_id, privileges FROM db_grants;

DROP TABLE db_grants;
DROP TABLE db_users;
ALTER TABLE db_users_new RENAME TO db_users;
ALTER TABLE db_grants_new RENAME TO db_grants;
CREATE INDEX db_grants_user ON db_grants(user_id);
