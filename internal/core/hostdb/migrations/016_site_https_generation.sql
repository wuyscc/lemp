-- A worker may hold a request while its SQLite ID is reused or retried.
ALTER TABLE site_https_setup ADD COLUMN generation TEXT NOT NULL DEFAULT '';

UPDATE site_https_setup SET generation = lower(hex(randomblob(16)));
