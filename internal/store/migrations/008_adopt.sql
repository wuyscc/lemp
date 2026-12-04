ALTER TABLE sites ADD COLUMN ssl INTEGER NOT NULL DEFAULT 0;      -- serve the domain's certificate over HTTPS
ALTER TABLE sites ADD COLUMN imported INTEGER NOT NULL DEFAULT 0; -- adopted installer vhost, not yet re-rendered by the panel
