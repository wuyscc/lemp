-- Uptime monitoring. Per-site HTTP probe is opt-in (monitor) with an optional path.
ALTER TABLE sites ADD COLUMN monitor INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sites ADD COLUMN monitor_path TEXT NOT NULL DEFAULT '/';

-- One row of thresholds and timing.
CREATE TABLE monitoring_settings (
    id               INTEGER PRIMARY KEY CHECK (id = 1),
    enabled          INTEGER NOT NULL DEFAULT 1,
    interval_seconds INTEGER NOT NULL DEFAULT 60,
    failures         INTEGER NOT NULL DEFAULT 2,   -- consecutive failures before an incident opens
    disk_percent     INTEGER NOT NULL DEFAULT 85,
    cert_days        INTEGER NOT NULL DEFAULT 14,
    cooldown_minutes INTEGER NOT NULL DEFAULT 60   -- per-check gap between alerts
);
INSERT INTO monitoring_settings (id) VALUES (1);

-- Current state per check key (helper, service:<unit>, disk, cert:<domain>, site:<domain>).
-- last_error is a fixed token, never helper or remote text.
CREATE TABLE check_state (
    key          TEXT PRIMARY KEY,
    kind         TEXT NOT NULL,
    name         TEXT NOT NULL,
    status       TEXT NOT NULL CHECK (status IN ('ok', 'failing', 'unknown')),
    since        INTEGER NOT NULL,
    last_checked INTEGER NOT NULL,
    last_error   TEXT NOT NULL DEFAULT '',
    fails        INTEGER NOT NULL DEFAULT 0,
    last_alert   INTEGER NOT NULL DEFAULT 0
);

-- notified = 1 when the opening alert went out (the recovery notice follows only then).
CREATE TABLE incidents (
    id        INTEGER PRIMARY KEY,
    key       TEXT NOT NULL,
    message   TEXT NOT NULL,
    opened_at INTEGER NOT NULL,
    closed_at INTEGER,
    notified  INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX incidents_open ON incidents (closed_at);

-- config is non-secret JSON; secret is a JSON object sealed with the key file in the data dir.
CREATE TABLE notification_channels (
    id         INTEGER PRIMARY KEY,
    name       TEXT NOT NULL UNIQUE,
    type       TEXT NOT NULL CHECK (type IN ('email', 'telegram', 'webhook')),
    enabled    INTEGER NOT NULL DEFAULT 1,
    config     TEXT NOT NULL DEFAULT '{}',
    secret     BLOB,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
