-- Phase 4: audit log, alerts and metrics.

CREATE TABLE audit_log (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    at          TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    -- Kept as text (not a foreign key) so entries outlive deleted users.
    actor_id    TEXT NOT NULL DEFAULT '',
    actor       TEXT NOT NULL,
    action      TEXT NOT NULL,
    target      TEXT NOT NULL DEFAULT '',
    status      INTEGER NOT NULL DEFAULT 0,
    remote_addr TEXT NOT NULL DEFAULT ''
);
CREATE INDEX audit_log_at ON audit_log(at);

CREATE TABLE alert_channels (
    id          TEXT PRIMARY KEY,
    name        TEXT NOT NULL UNIQUE,
    kind        TEXT NOT NULL CHECK (kind IN ('webhook', 'discord', 'slack', 'email')),
    -- Webhook URLs carry their own secret, so targets are encrypted.
    target_enc  BLOB NOT NULL,
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE TABLE alerts (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    at          TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    event       TEXT NOT NULL,
    -- Alerts with the same key are rate-limited together.
    key         TEXT NOT NULL,
    level       TEXT NOT NULL CHECK (level IN ('critical', 'warning', 'resolved', 'info')),
    title       TEXT NOT NULL,
    body        TEXT NOT NULL DEFAULT '',
    delivered   INTEGER NOT NULL DEFAULT 0,
    error       TEXT NOT NULL DEFAULT ''
);
CREATE INDEX alerts_key_at ON alerts(key, at);
CREATE INDEX alerts_at ON alerts(at);

-- One row per sample: the host, or the sum of a project's or database's
-- containers. ts is Unix seconds; rates are per second.
CREATE TABLE metrics (
    ts          INTEGER NOT NULL,
    scope       TEXT NOT NULL CHECK (scope IN ('host', 'project', 'service')),
    ref         TEXT NOT NULL DEFAULT '',
    cpu         REAL NOT NULL DEFAULT 0,      -- CPU cores in use (1.5 = one and a half)
    mem_bytes   INTEGER NOT NULL DEFAULT 0,
    mem_limit   INTEGER NOT NULL DEFAULT 0,   -- 0 = no limit (host: total RAM)
    net_rx      REAL NOT NULL DEFAULT 0,      -- bytes per second
    net_tx      REAL NOT NULL DEFAULT 0,
    disk_used   INTEGER NOT NULL DEFAULT 0,   -- host only
    disk_total  INTEGER NOT NULL DEFAULT 0,
    containers  INTEGER NOT NULL DEFAULT 0,
    restarts    INTEGER NOT NULL DEFAULT 0    -- container restarts since the previous sample
);
CREATE INDEX metrics_scope_ref_ts ON metrics(scope, ref, ts);
CREATE INDEX metrics_ts ON metrics(ts);
