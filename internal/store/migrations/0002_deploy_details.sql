ALTER TABLE deployments ADD COLUMN error TEXT;
ALTER TABLE deployments ADD COLUMN host_port INTEGER;
ALTER TABLE deployments ADD COLUMN build_strategy TEXT;
ALTER TABLE deployments ADD COLUMN started_at TEXT;
CREATE INDEX deployments_status ON deployments(status);
