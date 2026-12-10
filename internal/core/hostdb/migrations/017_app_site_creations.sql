CREATE TABLE app_site_creations (
    job_id TEXT PRIMARY KEY,
    creation_key TEXT NOT NULL,
    tool TEXT NOT NULL,
    domain TEXT NOT NULL,
    https_email TEXT NOT NULL DEFAULT '',
    started_at INTEGER NOT NULL,
    state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'ready', 'failed')),
    error TEXT NOT NULL DEFAULT '',
    site_id INTEGER REFERENCES sites(id) ON DELETE SET NULL
);

CREATE UNIQUE INDEX app_site_creations_pending_domain ON app_site_creations (domain) WHERE state = 'pending';
