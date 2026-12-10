-- Keep the deletion phase across panel restarts. Allocate a fresh ID when a
-- database or account is recreated so an old delete request cannot target it.
CREATE TABLE databases_new (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    name           TEXT NOT NULL UNIQUE,
    charset        TEXT NOT NULL,
    collation      TEXT NOT NULL,
    created_at     INTEGER NOT NULL,
    deletion_state TEXT NOT NULL DEFAULT '' CHECK (deletion_state IN ('', 'dropping', 'dropped'))
);

CREATE TABLE db_users_new (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    name           TEXT NOT NULL,
    host           TEXT NOT NULL,
    created_at     INTEGER NOT NULL,
    updated_at     INTEGER NOT NULL,
    deletion_state TEXT NOT NULL DEFAULT '' CHECK (deletion_state IN ('', 'dropping', 'dropped')),
    UNIQUE (name, host)
);

INSERT INTO databases_new (id, name, charset, collation, created_at)
SELECT id, name, charset, collation, created_at FROM databases;

INSERT INTO db_users_new (id, name, host, created_at, updated_at)
SELECT id, name, host, created_at, updated_at FROM db_users;

CREATE TABLE db_grants_new (
    database_id INTEGER NOT NULL REFERENCES databases_new(id) ON DELETE CASCADE,
    user_id     INTEGER NOT NULL REFERENCES db_users_new(id) ON DELETE CASCADE,
    privileges  TEXT NOT NULL,
    PRIMARY KEY (database_id, user_id)
);

INSERT INTO db_grants_new (database_id, user_id, privileges)
SELECT database_id, user_id, privileges FROM db_grants;

DROP TABLE db_grants;
DROP TABLE databases;
DROP TABLE db_users;
ALTER TABLE databases_new RENAME TO databases;
ALTER TABLE db_users_new RENAME TO db_users;
ALTER TABLE db_grants_new RENAME TO db_grants;
CREATE INDEX db_grants_user ON db_grants(user_id);
