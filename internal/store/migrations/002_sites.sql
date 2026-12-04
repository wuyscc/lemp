CREATE TABLE sites (
    id           INTEGER PRIMARY KEY,
    domain       TEXT NOT NULL UNIQUE,
    status       TEXT NOT NULL,              -- active | disabled
    php_version  TEXT NOT NULL DEFAULT '',   -- '' = static site
    root         TEXT NOT NULL DEFAULT '',   -- doc root relative to <sites_root>/<domain>
    redirects    TEXT NOT NULL DEFAULT '[]', -- JSON [{from,to,code}]
    auth_user    TEXT NOT NULL DEFAULT '',   -- '' = basic auth off
    auth_hash    TEXT NOT NULL DEFAULT '',   -- bcrypt
    pm           TEXT NOT NULL,
    max_children INTEGER NOT NULL,
    ini          TEXT NOT NULL DEFAULT '{}', -- JSON {key: int}
    created_at   INTEGER NOT NULL,
    updated_at   INTEGER NOT NULL
);

CREATE TABLE php_settings (
    version    TEXT PRIMARY KEY,
    ini        TEXT NOT NULL DEFAULT '{}',
    updated_at INTEGER NOT NULL
);
