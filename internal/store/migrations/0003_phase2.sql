-- Static sites
ALTER TABLE projects ADD COLUMN build_command TEXT;
ALTER TABLE projects ADD COLUMN output_dir TEXT;
-- GitHub App installation that can read the project's repo (repo_url holds owner/name)
ALTER TABLE projects ADD COLUMN github_installation_id INTEGER;

-- Where the deployment's code came from: upload, git, image or rollback
ALTER TABLE deployments ADD COLUMN source_kind TEXT NOT NULL DEFAULT 'upload';
ALTER TABLE deployments ADD COLUMN rollback_of TEXT REFERENCES deployments(id);
-- Preview deployments are grouped by key (e.g. "pr-12", a branch slug); '' for production
ALTER TABLE deployments ADD COLUMN preview_key TEXT NOT NULL DEFAULT '';
ALTER TABLE deployments ADD COLUMN repo TEXT;
-- Static deployments are served from this directory instead of a container
ALTER TABLE deployments ADD COLUMN static_root TEXT;
-- Set once the image/static files were garbage-collected (no rollback possible)
ALTER TABLE deployments ADD COLUMN artifact_removed INTEGER NOT NULL DEFAULT 0;
CREATE INDEX deployments_group ON deployments(project_id, environment, preview_key, status);

ALTER TABLE domains ADD COLUMN verified_at TEXT;
ALTER TABLE domains ADD COLUMN last_checked_at TEXT;
ALTER TABLE domains ADD COLUMN last_error TEXT;
