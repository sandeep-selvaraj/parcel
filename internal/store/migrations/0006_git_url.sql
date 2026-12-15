-- Projects that deploy from any public git repository (cloned by URL),
-- as opposed to a GitHub App connection (repo_url holds owner/name).
ALTER TABLE projects ADD COLUMN git_url TEXT;
