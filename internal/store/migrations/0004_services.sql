-- Managed databases (Postgres, MySQL, Redis), each one container + volume.
CREATE TABLE services (
    id               TEXT PRIMARY KEY,
    name             TEXT NOT NULL UNIQUE,
    kind             TEXT NOT NULL,          -- postgres, mysql, redis
    version          TEXT NOT NULL,          -- image tag, e.g. 17-alpine
    status           TEXT NOT NULL,          -- creating, running, failed
    error            TEXT,
    container_id     TEXT,
    password_enc     BLOB NOT NULL,          -- sealed with AAD service:<id>:password
    memory_limit_mb  INTEGER,
    backup_interval_hours INTEGER NOT NULL DEFAULT 24,  -- 0 disables scheduled backups
    backup_keep      INTEGER NOT NULL DEFAULT 7,
    created_at       TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

-- A link injects a service's connection URL into a project's deployments.
CREATE TABLE service_links (
    service_id  TEXT NOT NULL REFERENCES services(id) ON DELETE CASCADE,
    project_id  TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    env_prefix  TEXT NOT NULL DEFAULT '',     -- e.g. ANALYTICS_ → ANALYTICS_DATABASE_URL
    scope       TEXT NOT NULL DEFAULT 'all',  -- all, production or preview
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    PRIMARY KEY (service_id, project_id)
);

CREATE TABLE backups (
    id           TEXT PRIMARY KEY,
    service_id   TEXT NOT NULL REFERENCES services(id) ON DELETE CASCADE,
    status       TEXT NOT NULL,          -- running, done, failed
    trigger      TEXT NOT NULL,          -- manual, scheduled, pre-restore
    file         TEXT,                   -- local path while kept locally
    size_bytes   INTEGER NOT NULL DEFAULT 0,
    sha256       TEXT,
    remote_key   TEXT,                   -- object key in S3-compatible storage
    error        TEXT,
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    finished_at  TEXT
);
CREATE INDEX backups_service_created ON backups(service_id, created_at DESC);
