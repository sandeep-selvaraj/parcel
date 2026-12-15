CREATE TABLE users (
    id            TEXT PRIMARY KEY,
    email         TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    role          TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('owner', 'member')),
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE TABLE api_tokens (
    id          TEXT PRIMARY KEY,
    user_id     TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name        TEXT NOT NULL,
    token_hash  TEXT NOT NULL UNIQUE,
    last_used_at TEXT,
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE TABLE projects (
    id               TEXT PRIMARY KEY,
    name             TEXT NOT NULL UNIQUE,
    repo_url         TEXT,
    prod_branch      TEXT NOT NULL DEFAULT 'main',
    root_dir         TEXT NOT NULL DEFAULT '.',
    build_type       TEXT NOT NULL DEFAULT 'auto' CHECK (build_type IN ('auto', 'dockerfile', 'image', 'static')),
    image            TEXT,
    port             INTEGER NOT NULL DEFAULT 3000,
    cpu_limit        REAL,
    memory_limit_mb  INTEGER,
    created_at       TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE TABLE deployments (
    id            TEXT PRIMARY KEY,
    project_id    TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    environment   TEXT NOT NULL CHECK (environment IN ('production', 'preview')),
    git_sha       TEXT,
    git_ref       TEXT,
    pr_number     INTEGER,
    status        TEXT NOT NULL DEFAULT 'queued'
                  CHECK (status IN ('queued', 'building', 'deploying', 'ready', 'failed', 'cancelled', 'superseded')),
    image         TEXT,
    container_id  TEXT,
    url           TEXT,
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    finished_at   TEXT
);
CREATE INDEX deployments_project_created ON deployments(project_id, created_at DESC);

CREATE TABLE env_vars (
    project_id  TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    scope       TEXT NOT NULL CHECK (scope IN ('production', 'preview')),
    key         TEXT NOT NULL,
    value_enc   BLOB NOT NULL,
    PRIMARY KEY (project_id, scope, key)
);

CREATE TABLE domains (
    hostname    TEXT PRIMARY KEY,
    project_id  TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    verified    INTEGER NOT NULL DEFAULT 0,
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
