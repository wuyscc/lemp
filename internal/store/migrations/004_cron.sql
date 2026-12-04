-- Per-site cron entries; the helper renders /etc/cron.d/lemp-<domain> from them.
CREATE TABLE cron_entries (
    id         INTEGER PRIMARY KEY,
    site_id    INTEGER NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
    schedule   TEXT NOT NULL,                -- 5 numeric fields or @daily etc.
    kind       TEXT NOT NULL,                -- php | artisan
    script     TEXT NOT NULL DEFAULT '',     -- .php path relative to the site dir (kind php)
    enabled    INTEGER NOT NULL DEFAULT 1,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE INDEX cron_entries_site ON cron_entries(site_id);
