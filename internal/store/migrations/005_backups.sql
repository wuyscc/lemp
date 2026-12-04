-- Backup jobs (per-site schedule + retention) and run history. Archives live
-- in the helper's root-only backup dir; this only records what ran.
CREATE TABLE backup_jobs (
    id          INTEGER PRIMARY KEY,
    site_id     INTEGER NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
    schedule    TEXT NOT NULL,                -- 5 numeric fields or @daily etc.
    keep_last   INTEGER NOT NULL DEFAULT 7,   -- 0 = no count limit
    keep_days   INTEGER NOT NULL DEFAULT 0,   -- 0 = no age limit
    databases   TEXT NOT NULL DEFAULT '[]',   -- JSON [name]: registered databases dumped with the site
    encrypted   INTEGER NOT NULL DEFAULT 0,
    secret      BLOB,                         -- passphrase sealed with the key file in the data dir; NULL when not encrypted
    enabled     INTEGER NOT NULL DEFAULT 1,
    last_run_at INTEGER NOT NULL DEFAULT 0,   -- start of the latest run, scheduled or manual
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL
);
CREATE INDEX backup_jobs_site ON backup_jobs(site_id);

-- job_id is NULL once its job is deleted; archives are kept either way.
CREATE TABLE backup_runs (
    id             INTEGER PRIMARY KEY,
    job_id         INTEGER REFERENCES backup_jobs(id) ON DELETE SET NULL,
    site_id        INTEGER REFERENCES sites(id) ON DELETE SET NULL,
    domain         TEXT NOT NULL,
    source         TEXT NOT NULL,                 -- manual | schedule
    status         TEXT NOT NULL,                 -- running | ok | failed
    archive_id     TEXT NOT NULL DEFAULT '',
    size           INTEGER NOT NULL DEFAULT 0,
    sha256         TEXT NOT NULL DEFAULT '',
    encrypted      INTEGER NOT NULL DEFAULT 0,
    databases      TEXT NOT NULL DEFAULT '[]',
    error          TEXT NOT NULL DEFAULT '',      -- fixed token, never helper text
    started_at     INTEGER NOT NULL,
    finished_at    INTEGER NOT NULL DEFAULT 0,
    restore_status TEXT NOT NULL DEFAULT '',      -- '' | running | ok | failed
    restore_error  TEXT NOT NULL DEFAULT '',
    restored_at    INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX backup_runs_job ON backup_runs(job_id);
CREATE INDEX backup_runs_site ON backup_runs(site_id);
