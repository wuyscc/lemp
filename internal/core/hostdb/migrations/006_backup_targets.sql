-- Remote backup targets (S3-compatible, SFTP). config holds the non-secret
-- settings as JSON; secret is a JSON object of the credentials sealed with the
-- key file in the data dir (see backups.go), NULL until set.
CREATE TABLE backup_targets (
    id         INTEGER PRIMARY KEY,
    name       TEXT NOT NULL UNIQUE,
    type       TEXT NOT NULL CHECK (type IN ('s3', 'sftp')),
    config     TEXT NOT NULL DEFAULT '{}',
    secret     BLOB,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

-- A job with a target pushes every successful archive; keep_local = 0 removes
-- the local copy after a verified push. A target in use cannot be deleted.
ALTER TABLE backup_jobs ADD COLUMN target_id INTEGER REFERENCES backup_targets(id) ON DELETE RESTRICT;
ALTER TABLE backup_jobs ADD COLUMN keep_local INTEGER NOT NULL DEFAULT 1;

-- target_id is where this run's remote copy lives (it survives job edits).
-- local_present is 0 once the local archive was removed (keep_local = 0).
ALTER TABLE backup_runs ADD COLUMN target_id INTEGER REFERENCES backup_targets(id) ON DELETE SET NULL;
ALTER TABLE backup_runs ADD COLUMN remote_status TEXT NOT NULL DEFAULT '';  -- '' | running | ok | failed
ALTER TABLE backup_runs ADD COLUMN remote_error TEXT NOT NULL DEFAULT '';   -- fixed token
ALTER TABLE backup_runs ADD COLUMN local_present INTEGER NOT NULL DEFAULT 1;
