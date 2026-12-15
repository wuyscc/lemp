ALTER TABLE backup_jobs ADD COLUMN rotation_at INTEGER;
ALTER TABLE backup_jobs ADD COLUMN rotation_removed INTEGER NOT NULL DEFAULT 0;
ALTER TABLE backup_jobs ADD COLUMN rotation_error TEXT NOT NULL DEFAULT '';
