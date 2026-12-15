package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/sandeep-selvaraj/parcel/internal/ids"
)

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

// ErrConflict is returned when a unique constraint is violated.
var ErrConflict = errors.New("already exists")

const nowExpr = `strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`

// Deployment statuses.
const (
	StatusQueued     = "queued"
	StatusBuilding   = "building"
	StatusDeploying  = "deploying"
	StatusReady      = "ready"
	StatusFailed     = "failed"
	StatusCancelled  = "cancelled"
	StatusSuperseded = "superseded"
)

// Terminal reports whether no further status changes will happen.
func Terminal(status string) bool {
	switch status {
	case StatusReady, StatusFailed, StatusCancelled, StatusSuperseded:
		return true
	}
	return false
}

// Environments.
const (
	EnvProduction = "production"
	EnvPreview    = "preview"
)

// Project build types.
const (
	BuildAuto       = "auto"       // Dockerfile if present, else Railpack
	BuildDockerfile = "dockerfile" // require a Dockerfile
	BuildImage      = "image"      // deploy a prebuilt image
	BuildStatic     = "static"     // static output served by Caddy (Phase 2)
)

var projectNameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)

// ValidProjectName reports whether name can be used as a DNS label. "--"
// is reserved: preview hosts are <project>--<key>, so forbidding it keeps
// a preview's host from ever matching another project's.
func ValidProjectName(name string) bool {
	return projectNameRE.MatchString(name) && !strings.Contains(name, "--")
}

func isUniqueErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// ---- Projects ----

// Project is an app that can be deployed.
type Project struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	RepoURL string `json:"repo_url,omitempty"`
	// GitURL is a public git repository cloned for each deploy
	// (https://host/owner/repo.git), independent of the GitHub App.
	GitURL        string   `json:"git_url,omitempty"`
	ProdBranch    string   `json:"prod_branch"`
	RootDir       string   `json:"root_dir"`
	BuildType     string   `json:"build_type"`
	Image         string   `json:"image,omitempty"`
	Port          int      `json:"port"`
	CPULimit      *float64 `json:"cpu_limit,omitempty"`
	MemoryLimitMB *int     `json:"memory_limit_mb,omitempty"`
	// Static sites: optional build command and output directory overrides.
	BuildCommand string `json:"build_command,omitempty"`
	OutputDir    string `json:"output_dir,omitempty"`
	// GitHubInstallationID is the GitHub App installation for RepoURL.
	GitHubInstallationID int64  `json:"github_installation_id,omitempty"`
	CreatedAt            string `json:"created_at"`
}

const projectCols = `id, name, COALESCE(repo_url, ''), prod_branch, root_dir, build_type,
	COALESCE(image, ''), port, cpu_limit, memory_limit_mb, COALESCE(build_command, ''),
	COALESCE(output_dir, ''), COALESCE(github_installation_id, 0), created_at, COALESCE(git_url, '')`

func scanProject(row interface{ Scan(...any) error }) (Project, error) {
	var p Project
	var cpu sql.NullFloat64
	var mem sql.NullInt64
	err := row.Scan(&p.ID, &p.Name, &p.RepoURL, &p.ProdBranch, &p.RootDir, &p.BuildType,
		&p.Image, &p.Port, &cpu, &mem, &p.BuildCommand, &p.OutputDir, &p.GitHubInstallationID, &p.CreatedAt, &p.GitURL)
	if cpu.Valid {
		p.CPULimit = &cpu.Float64
	}
	if mem.Valid {
		m := int(mem.Int64)
		p.MemoryLimitMB = &m
	}
	return p, err
}

// CreateProject inserts a project, filling in defaults and its ID.
func (s *Store) CreateProject(ctx context.Context, p Project) (Project, error) {
	if !ValidProjectName(p.Name) {
		return Project{}, fmt.Errorf("invalid project name %q: use 1-40 lowercase letters, digits or single dashes", p.Name)
	}
	if p.BuildType == "" {
		p.BuildType = BuildAuto
	}
	if p.Port == 0 {
		p.Port = 3000
	}
	if p.ProdBranch == "" {
		p.ProdBranch = "main"
	}
	if p.RootDir == "" {
		p.RootDir = "."
	}
	p.ID = ids.New("prj")
	_, err := s.DB.ExecContext(ctx, `INSERT INTO projects
		(id, name, repo_url, prod_branch, root_dir, build_type, image, port, cpu_limit, memory_limit_mb,
		 build_command, output_dir, git_url)
		VALUES (?, ?, NULLIF(?, ''), ?, ?, ?, NULLIF(?, ''), ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''))`,
		p.ID, p.Name, p.RepoURL, p.ProdBranch, p.RootDir, p.BuildType, p.Image, p.Port, p.CPULimit, p.MemoryLimitMB,
		p.BuildCommand, p.OutputDir, p.GitURL)
	if isUniqueErr(err) {
		return Project{}, fmt.Errorf("project %q: %w", p.Name, ErrConflict)
	}
	if err != nil {
		return Project{}, err
	}
	return s.GetProject(ctx, p.Name)
}

// GetProject looks a project up by name or ID.
func (s *Store) GetProject(ctx context.Context, nameOrID string) (Project, error) {
	p, err := scanProject(s.DB.QueryRowContext(ctx,
		`SELECT `+projectCols+` FROM projects WHERE name = ? OR id = ?`, nameOrID, nameOrID))
	return p, notFound(err)
}

// ListProjects returns all projects by name.
func (s *Store) ListProjects(ctx context.Context) ([]Project, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+projectCols+` FROM projects ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// UpdateProjectSettings changes a project's build and git settings.
func (s *Store) UpdateProjectSettings(ctx context.Context, p Project) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE projects SET build_type = ?, image = NULLIF(?, ''),
		port = ?, root_dir = ?, cpu_limit = ?, memory_limit_mb = ?, build_command = NULLIF(?, ''),
		output_dir = NULLIF(?, ''), repo_url = NULLIF(?, ''), prod_branch = ?, git_url = NULLIF(?, '')
		WHERE id = ?`,
		p.BuildType, p.Image, p.Port, p.RootDir, p.CPULimit, p.MemoryLimitMB, p.BuildCommand,
		p.OutputDir, p.RepoURL, p.ProdBranch, p.GitURL, p.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ProjectsForRepo returns the projects connected to a GitHub repo
// ("owner/name", compared case-insensitively).
func (s *Store) ProjectsForRepo(ctx context.Context, repo string) ([]Project, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+projectCols+` FROM projects
		WHERE lower(repo_url) = lower(?) ORDER BY name`, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SetGitHubInstallation records which App installation can read the repo.
func (s *Store) SetGitHubInstallation(ctx context.Context, projectID string, installationID int64) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE projects SET github_installation_id = ? WHERE id = ?`,
		installationID, projectID)
	return err
}

// ---- Deployments ----

// Deployment sources.
const (
	SourceUpload   = "upload"   // tarball uploaded by the CLI
	SourceGit      = "git"      // fetched from GitHub at GitSHA
	SourceImage    = "image"    // project's prebuilt image
	SourceClone    = "clone"    // cloned from the project's GitURL at GitRef
	SourceRollback = "rollback" // reuses RollbackOf's artifact
)

// Deployment is one build-and-run of a project.
type Deployment struct {
	ID            string `json:"id"`
	ProjectID     string `json:"project_id"`
	Environment   string `json:"environment"`
	GitSHA        string `json:"git_sha,omitempty"`
	GitRef        string `json:"git_ref,omitempty"`
	Status        string `json:"status"`
	Image         string `json:"image,omitempty"`
	ContainerID   string `json:"container_id,omitempty"`
	HostPort      int    `json:"host_port,omitempty"`
	URL           string `json:"url,omitempty"`
	BuildStrategy string `json:"build_strategy,omitempty"`
	Error         string `json:"error,omitempty"`
	SourceKind    string `json:"source_kind"`
	RollbackOf    string `json:"rollback_of,omitempty"`
	PreviewKey    string `json:"preview_key,omitempty"`
	PRNumber      int    `json:"pr_number,omitempty"`
	Repo          string `json:"repo,omitempty"`
	StaticRoot    string `json:"static_root,omitempty"`
	// ArtifactRemoved means the image or static files were cleaned up, so
	// the deployment can no longer be rolled back to.
	ArtifactRemoved bool   `json:"artifact_removed,omitempty"`
	CreatedAt       string `json:"created_at"`
	StartedAt       string `json:"started_at,omitempty"`
	FinishedAt      string `json:"finished_at,omitempty"`
}

// HasArtifact reports whether there is a built image or static output to
// run (and so to roll back to).
func (d Deployment) HasArtifact() bool {
	return !d.ArtifactRemoved && (d.StaticRoot != "" || d.Image != "")
}

const deploymentCols = `id, project_id, environment, COALESCE(git_sha, ''), COALESCE(git_ref, ''),
	status, COALESCE(image, ''), COALESCE(container_id, ''), COALESCE(host_port, 0), COALESCE(url, ''),
	COALESCE(build_strategy, ''), COALESCE(error, ''), source_kind, COALESCE(rollback_of, ''), preview_key,
	COALESCE(pr_number, 0), COALESCE(repo, ''), COALESCE(static_root, ''), artifact_removed,
	created_at, COALESCE(started_at, ''), COALESCE(finished_at, '')`

func scanDeployment(row interface{ Scan(...any) error }) (Deployment, error) {
	var d Deployment
	err := row.Scan(&d.ID, &d.ProjectID, &d.Environment, &d.GitSHA, &d.GitRef, &d.Status, &d.Image,
		&d.ContainerID, &d.HostPort, &d.URL, &d.BuildStrategy, &d.Error, &d.SourceKind, &d.RollbackOf,
		&d.PreviewKey, &d.PRNumber, &d.Repo, &d.StaticRoot, &d.ArtifactRemoved,
		&d.CreatedAt, &d.StartedAt, &d.FinishedAt)
	return d, err
}

// CreateDeployment inserts a queued deployment and returns it.
func (s *Store) CreateDeployment(ctx context.Context, d Deployment) (Deployment, error) {
	if d.Environment == "" {
		d.Environment = EnvProduction
	}
	if d.SourceKind == "" {
		d.SourceKind = SourceUpload
	}
	if (d.Environment == EnvPreview) != (d.PreviewKey != "") {
		return Deployment{}, errors.New("preview deployments need a preview key, and only they may have one")
	}
	d.ID = ids.New("dpl")
	_, err := s.DB.ExecContext(ctx, `INSERT INTO deployments (id, project_id, environment, git_sha, git_ref,
		status, source_kind, rollback_of, preview_key, pr_number, repo, image)
		VALUES (?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), ?, ?, NULLIF(?, ''), ?, NULLIF(?, 0), NULLIF(?, ''), NULLIF(?, ''))`,
		d.ID, d.ProjectID, d.Environment, d.GitSHA, d.GitRef, StatusQueued, d.SourceKind, d.RollbackOf,
		d.PreviewKey, d.PRNumber, d.Repo, d.Image)
	if err != nil {
		return Deployment{}, err
	}
	return s.GetDeployment(ctx, d.ID)
}

// GetDeployment returns one deployment.
func (s *Store) GetDeployment(ctx context.Context, id string) (Deployment, error) {
	d, err := scanDeployment(s.DB.QueryRowContext(ctx,
		`SELECT `+deploymentCols+` FROM deployments WHERE id = ?`, id))
	return d, notFound(err)
}

// ListDeployments returns a project's deployments, newest first.
func (s *Store) ListDeployments(ctx context.Context, projectID string, limit int) ([]Deployment, error) {
	return s.queryDeployments(ctx, `SELECT `+deploymentCols+` FROM deployments
		WHERE project_id = ? ORDER BY created_at DESC, rowid DESC LIMIT ?`, projectID, limit)
}

// ActiveDeployments returns every deployment currently serving traffic,
// i.e. the routes Caddy should have.
func (s *Store) ActiveDeployments(ctx context.Context) ([]Deployment, error) {
	return s.queryDeployments(ctx, `SELECT `+deploymentCols+` FROM deployments
		WHERE status = ? ORDER BY created_at`, StatusReady)
}

// ActiveIn returns the ready deployments of a project's environment group
// (production, or one preview key), oldest first.
func (s *Store) ActiveIn(ctx context.Context, projectID, env, previewKey string) ([]Deployment, error) {
	return s.queryDeployments(ctx, `SELECT `+deploymentCols+` FROM deployments
		WHERE project_id = ? AND environment = ? AND preview_key = ? AND status = ?
		ORDER BY created_at, rowid`, projectID, env, previewKey, StatusReady)
}

// RetiredWithArtifacts returns a project's finished, non-serving
// deployments that still have an image or static files, newest first.
func (s *Store) RetiredWithArtifacts(ctx context.Context, projectID string) ([]Deployment, error) {
	return s.queryDeployments(ctx, `SELECT `+deploymentCols+` FROM deployments
		WHERE project_id = ? AND status IN (?, ?, ?) AND artifact_removed = 0
		  AND (static_root IS NOT NULL OR image IS NOT NULL)
		ORDER BY created_at DESC, rowid DESC`, projectID, StatusSuperseded, StatusFailed, StatusCancelled)
}

// UnfinishedDeployments returns deployments that were queued or in progress.
func (s *Store) UnfinishedDeployments(ctx context.Context) ([]Deployment, error) {
	return s.queryDeployments(ctx, `SELECT `+deploymentCols+` FROM deployments
		WHERE status IN (?, ?, ?) ORDER BY created_at`, StatusQueued, StatusBuilding, StatusDeploying)
}

func (s *Store) queryDeployments(ctx context.Context, q string, args ...any) ([]Deployment, error) {
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Deployment
	for rows.Next() {
		d, err := scanDeployment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// DeploymentUpdate is a partial update; nil fields are left unchanged.
type DeploymentUpdate struct {
	Status        *string
	Image         *string
	ContainerID   *string
	HostPort      *int
	URL           *string
	BuildStrategy *string
	Error         *string
	StaticRoot    *string
	GitSHA        *string
	// ArtifactRemoved can only be set (to true).
	ArtifactRemoved bool
}

// UpdateDeployment applies u. Moving to building stamps started_at;
// moving to a terminal status stamps finished_at.
func (s *Store) UpdateDeployment(ctx context.Context, id string, u DeploymentUpdate) error {
	var sets []string
	var args []any
	add := func(col string, v any) {
		sets = append(sets, col+" = ?")
		args = append(args, v)
	}
	if u.Status != nil {
		add("status", *u.Status)
		if *u.Status == StatusBuilding {
			sets = append(sets, "started_at = "+nowExpr)
		}
		if Terminal(*u.Status) {
			sets = append(sets, "finished_at = COALESCE(finished_at, "+nowExpr+")")
		}
	}
	if u.Image != nil {
		add("image", *u.Image)
	}
	if u.ContainerID != nil {
		add("container_id", *u.ContainerID)
	}
	if u.HostPort != nil {
		add("host_port", *u.HostPort)
	}
	if u.URL != nil {
		add("url", *u.URL)
	}
	if u.BuildStrategy != nil {
		add("build_strategy", *u.BuildStrategy)
	}
	if u.Error != nil {
		add("error", *u.Error)
	}
	if u.StaticRoot != nil {
		add("static_root", *u.StaticRoot)
	}
	if u.GitSHA != nil {
		add("git_sha", *u.GitSHA)
	}
	if u.ArtifactRemoved {
		add("artifact_removed", 1)
	}
	if len(sets) == 0 {
		return nil
	}
	args = append(args, id)
	res, err := s.DB.ExecContext(ctx, `UPDATE deployments SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Ptr returns a pointer to v, for building DeploymentUpdates.
func Ptr[T any](v T) *T { return &v }

// ---- Env vars ----

// EnvVar is a decrypted environment variable.
type EnvVar struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Scope string `json:"scope"`
}

var envKeyRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ValidEnvKey reports whether k is a valid environment variable name.
func ValidEnvKey(k string) bool { return envKeyRE.MatchString(k) }

func envAAD(projectID, scope, key string) []byte {
	return []byte("env:" + projectID + ":" + scope + ":" + key)
}

// Sealer encrypts and decrypts secret values (implemented by secrets.Box).
type Sealer interface {
	Seal(plaintext, aad []byte) ([]byte, error)
	Open(sealed, aad []byte) ([]byte, error)
}

// SetEnvVar creates or replaces an encrypted env var.
func (s *Store) SetEnvVar(ctx context.Context, box Sealer, projectID, scope, key, value string) error {
	if !ValidEnvKey(key) {
		return fmt.Errorf("invalid env var name %q", key)
	}
	if scope != EnvProduction && scope != EnvPreview {
		return fmt.Errorf("invalid scope %q: use production or preview", scope)
	}
	sealed, err := box.Seal([]byte(value), envAAD(projectID, scope, key))
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO env_vars (project_id, scope, key, value_enc) VALUES (?, ?, ?, ?)
		ON CONFLICT (project_id, scope, key) DO UPDATE SET value_enc = excluded.value_enc`,
		projectID, scope, key, sealed)
	return err
}

// DeleteEnvVar removes an env var; it returns ErrNotFound if absent.
func (s *Store) DeleteEnvVar(ctx context.Context, projectID, scope, key string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM env_vars WHERE project_id = ? AND scope = ? AND key = ?`,
		projectID, scope, key)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListEnvVars returns a project's decrypted env vars for scope, by key.
func (s *Store) ListEnvVars(ctx context.Context, box Sealer, projectID, scope string) ([]EnvVar, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT key, value_enc FROM env_vars
		WHERE project_id = ? AND scope = ? ORDER BY key`, projectID, scope)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EnvVar
	for rows.Next() {
		var key string
		var sealed []byte
		if err := rows.Scan(&key, &sealed); err != nil {
			return nil, err
		}
		v, err := box.Open(sealed, envAAD(projectID, scope, key))
		if err != nil {
			return nil, fmt.Errorf("env var %s: %w", key, err)
		}
		out = append(out, EnvVar{Key: key, Value: string(v), Scope: scope})
	}
	return out, rows.Err()
}

// ---- Users and API tokens ----

// User is an account that can call the API.
type User struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Role  string `json:"role"`
}

// EnsureUser returns the user with email, creating it (with login
// disabled until a password is set) if needed.
func (s *Store) EnsureUser(ctx context.Context, email, role string) (User, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || !strings.Contains(email, "@") {
		return User{}, fmt.Errorf("invalid email %q", email)
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO users (id, email, password_hash, role) VALUES (?, ?, '!', ?)
		ON CONFLICT (email) DO NOTHING`, ids.New("usr"), email, role)
	if err != nil {
		return User{}, err
	}
	var u User
	err = s.DB.QueryRowContext(ctx, `SELECT id, email, role FROM users WHERE email = ?`, email).
		Scan(&u.ID, &u.Email, &u.Role)
	return u, err
}

// TokenPrefix marks Parcel API tokens so they're easy to spot in leaks.
const TokenPrefix = "pcl_"

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// CreateAPIToken issues a token for userID and returns it in plaintext.
// Only its hash is stored, so it can't be shown again.
func (s *Store) CreateAPIToken(ctx context.Context, userID, name string) (string, error) {
	token := TokenPrefix + ids.Random(24)
	_, err := s.DB.ExecContext(ctx, `INSERT INTO api_tokens (id, user_id, name, token_hash) VALUES (?, ?, ?, ?)`,
		ids.New("tok"), userID, name, hashToken(token))
	if err != nil {
		return "", err
	}
	return token, nil
}

// UserForToken resolves a plaintext token to its user and records its use.
func (s *Store) UserForToken(ctx context.Context, token string) (User, error) {
	if !strings.HasPrefix(token, TokenPrefix) {
		return User{}, ErrNotFound
	}
	h := hashToken(token)
	var u User
	err := s.DB.QueryRowContext(ctx, `SELECT u.id, u.email, u.role FROM api_tokens t
		JOIN users u ON u.id = t.user_id WHERE t.token_hash = ?`, h).Scan(&u.ID, &u.Email, &u.Role)
	if err != nil {
		return User{}, notFound(err)
	}
	_, _ = s.DB.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = `+nowExpr+` WHERE token_hash = ?`, h)
	return u, nil
}
