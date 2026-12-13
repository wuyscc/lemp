-- Failed panel logins counted per client IP across all usernames, and the
-- bans they lead to. A ban row outlives its ban so repeat strikes escalate.
CREATE TABLE ip_failures (
    ip           TEXT PRIMARY KEY,
    count        INTEGER NOT NULL,
    window_start INTEGER NOT NULL
);

CREATE TABLE ip_bans (
    ip         TEXT PRIMARY KEY,
    until      INTEGER NOT NULL,
    reason     TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    strikes    INTEGER NOT NULL DEFAULT 1
);
