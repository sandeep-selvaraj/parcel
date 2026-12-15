package store

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"

	"github.com/sandeep-selvaraj/parcel/internal/ids"
)

// Service kinds.
const (
	KindPostgres = "postgres"
	KindMySQL    = "mysql"
	KindRedis    = "redis"
)

// Service statuses.
const (
	ServiceCreating = "creating"
	ServiceRunning  = "running"
	ServiceFailed   = "failed"
)

// Service is a managed database.
type Service struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	Kind                string `json:"kind"`
	Version             string `json:"version"`
	Status              string `json:"status"`
	Error               string `json:"error,omitempty"`
	ContainerID         string `json:"container_id,omitempty"`
	MemoryLimitMB       *int   `json:"memory_limit_mb,omitempty"`
	BackupIntervalHours int    `json:"backup_interval_hours"`
	BackupKeep          int    `json:"backup_keep"`
	CreatedAt           string `json:"created_at"`
	// Password is only filled in by GetServiceSecret.
	Password string `json:"-"`
}

// ValidServiceName reports whether name can be used for a service (it
// becomes part of the container's DNS name).
func ValidServiceName(name string) bool { return ValidProjectName(name) }

var versionRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ValidServiceVersion reports whether v is a plausible image tag.
func ValidServiceVersion(v string) bool { return versionRE.MatchString(v) }

func serviceAAD(id string) []byte { return []byte("service:" + id + ":password") }

const serviceCols = `id, name, kind, version, status, COALESCE(error, ''), COALESCE(container_id, ''),
	memory_limit_mb, backup_interval_hours, backup_keep, created_at`

func scanService(row interface{ Scan(...any) error }) (Service, error) {
	var sv Service
	var mem sql.NullInt64
	err := row.Scan(&sv.ID, &sv.Name, &sv.Kind, &sv.Version, &sv.Status, &sv.Error, &sv.ContainerID,
		&mem, &sv.BackupIntervalHours, &sv.BackupKeep, &sv.CreatedAt)
	if mem.Valid {
		m := int(mem.Int64)
		sv.MemoryLimitMB = &m
	}
	return sv, notFound(err)
}

// CreateService inserts a service in the creating state with its sealed
// password.
func (s *Store) CreateService(ctx context.Context, box Sealer, sv Service, password string) (Service, error) {
	if !ValidServiceName(sv.Name) {
		return Service{}, fmt.Errorf("invalid service name %q: use 1-40 lowercase letters, digits or single dashes", sv.Name)
	}
	switch sv.Kind {
	case KindPostgres, KindMySQL, KindRedis:
	default:
		return Service{}, fmt.Errorf("unknown service kind %q: use postgres, mysql or redis", sv.Kind)
	}
	if !ValidServiceVersion(sv.Version) {
		return Service{}, fmt.Errorf("invalid version %q", sv.Version)
	}
	if sv.BackupKeep <= 0 {
		sv.BackupKeep = 7
	}
	sv.ID = ids.New("svc")
	sv.Status = ServiceCreating
	sealed, err := box.Seal([]byte(password), serviceAAD(sv.ID))
	if err != nil {
		return Service{}, err
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO services (id, name, kind, version, status, password_enc,
		memory_limit_mb, backup_interval_hours, backup_keep) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sv.ID, sv.Name, sv.Kind, sv.Version, sv.Status, sealed, sv.MemoryLimitMB, sv.BackupIntervalHours, sv.BackupKeep)
	if isUniqueErr(err) {
		return Service{}, fmt.Errorf("%w: a service named %s already exists", ErrConflict, sv.Name)
	}
	if err != nil {
		return Service{}, err
	}
	return s.GetService(ctx, sv.ID)
}

// GetService finds a service by ID or name.
func (s *Store) GetService(ctx context.Context, idOrName string) (Service, error) {
	return scanService(s.DB.QueryRowContext(ctx, `SELECT `+serviceCols+` FROM services WHERE id = ? OR name = ?`,
		idOrName, idOrName))
}

// GetServiceSecret is GetService plus the decrypted password.
func (s *Store) GetServiceSecret(ctx context.Context, box Sealer, idOrName string) (Service, error) {
	sv, err := s.GetService(ctx, idOrName)
	if err != nil {
		return sv, err
	}
	var sealed []byte
	if err := s.DB.QueryRowContext(ctx, `SELECT password_enc FROM services WHERE id = ?`, sv.ID).Scan(&sealed); err != nil {
		return sv, err
	}
	pw, err := box.Open(sealed, serviceAAD(sv.ID))
	if err != nil {
		return sv, fmt.Errorf("decrypt password for %s: %w", sv.Name, err)
	}
	sv.Password = string(pw)
	return sv, nil
}

// ListServices returns all services by name.
func (s *Store) ListServices(ctx context.Context) ([]Service, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+serviceCols+` FROM services ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Service
	for rows.Next() {
		sv, err := scanService(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sv)
	}
	return out, rows.Err()
}

// SetServiceState records the service's status, container and error.
func (s *Store) SetServiceState(ctx context.Context, id, status, containerID, errMsg string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE services SET status = ?, container_id = NULLIF(?, ''),
		error = NULLIF(?, '') WHERE id = ?`, status, containerID, errMsg, id)
	return err
}

// UpdateServiceSettings saves backup and resource settings.
func (s *Store) UpdateServiceSettings(ctx context.Context, sv Service) error {
	if sv.BackupIntervalHours < 0 || sv.BackupKeep < 1 {
		return fmt.Errorf("backup_interval_hours must be >= 0 and backup_keep >= 1")
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE services SET memory_limit_mb = ?, backup_interval_hours = ?,
		backup_keep = ? WHERE id = ?`, sv.MemoryLimitMB, sv.BackupIntervalHours, sv.BackupKeep, sv.ID)
	return oneRow(res, err)
}

// DeleteService removes a service, its links and backup records.
func (s *Store) DeleteService(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM services WHERE id = ?`, id)
	return oneRow(res, err)
}

func oneRow(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---- links ----

// Link scopes.
const (
	LinkAll        = "all"
	LinkProduction = EnvProduction
	LinkPreview    = EnvPreview
)

// Link connects a service to a project.
type Link struct {
	ServiceID   string `json:"service_id"`
	ServiceName string `json:"service"`
	ServiceKind string `json:"kind"`
	ProjectID   string `json:"project_id"`
	ProjectName string `json:"project"`
	EnvPrefix   string `json:"env_prefix"`
	Scope       string `json:"scope"`
	CreatedAt   string `json:"created_at"`
}

var envPrefixRE = regexp.MustCompile(`^([A-Z][A-Z0-9_]*_)?$`)

// ValidEnvPrefix reports whether p can prefix an env var name ("" or
// uppercase ending in "_").
func ValidEnvPrefix(p string) bool { return envPrefixRE.MatchString(p) }

// LinkService links (or re-links with new settings) a service to a project.
func (s *Store) LinkService(ctx context.Context, serviceID, projectID, prefix, scope string) error {
	if !ValidEnvPrefix(prefix) {
		return fmt.Errorf("env prefix must be uppercase letters, digits and _, ending in _ (e.g. ANALYTICS_)")
	}
	switch scope {
	case LinkAll, LinkProduction, LinkPreview:
	default:
		return fmt.Errorf("scope must be all, production or preview")
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO service_links (service_id, project_id, env_prefix, scope)
		VALUES (?, ?, ?, ?) ON CONFLICT (service_id, project_id) DO UPDATE
		SET env_prefix = excluded.env_prefix, scope = excluded.scope`, serviceID, projectID, prefix, scope)
	return err
}

// UnlinkService removes a link.
func (s *Store) UnlinkService(ctx context.Context, serviceID, projectID string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM service_links WHERE service_id = ? AND project_id = ?`,
		serviceID, projectID)
	return oneRow(res, err)
}

// ListLinks returns links filtered by service and/or project ID ("" = any).
func (s *Store) ListLinks(ctx context.Context, serviceID, projectID string) ([]Link, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT l.service_id, s.name, s.kind, l.project_id, p.name,
		l.env_prefix, l.scope, l.created_at
		FROM service_links l JOIN services s ON s.id = l.service_id JOIN projects p ON p.id = l.project_id
		WHERE (? = '' OR l.service_id = ?) AND (? = '' OR l.project_id = ?)
		ORDER BY p.name, s.name`, serviceID, serviceID, projectID, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Link
	for rows.Next() {
		var l Link
		if err := rows.Scan(&l.ServiceID, &l.ServiceName, &l.ServiceKind, &l.ProjectID, &l.ProjectName,
			&l.EnvPrefix, &l.Scope, &l.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// ---- backups ----

// Backup statuses and triggers.
const (
	BackupRunning = "running"
	BackupDone    = "done"
	BackupFailed  = "failed"

	TriggerManual     = "manual"
	TriggerScheduled  = "scheduled"
	TriggerPreRestore = "pre-restore"
)

// Backup is one dump of a service.
type Backup struct {
	ID         string `json:"id"`
	ServiceID  string `json:"service_id"`
	Status     string `json:"status"`
	Trigger    string `json:"trigger"`
	File       string `json:"-"`
	Local      bool   `json:"local"`
	SizeBytes  int64  `json:"size_bytes"`
	SHA256     string `json:"sha256,omitempty"`
	RemoteKey  string `json:"remote_key,omitempty"`
	Error      string `json:"error,omitempty"`
	CreatedAt  string `json:"created_at"`
	FinishedAt string `json:"finished_at,omitempty"`
}

const backupCols = `id, service_id, status, trigger, COALESCE(file, ''), size_bytes, COALESCE(sha256, ''),
	COALESCE(remote_key, ''), COALESCE(error, ''), created_at, COALESCE(finished_at, '')`

func scanBackup(row interface{ Scan(...any) error }) (Backup, error) {
	var b Backup
	err := row.Scan(&b.ID, &b.ServiceID, &b.Status, &b.Trigger, &b.File, &b.SizeBytes, &b.SHA256,
		&b.RemoteKey, &b.Error, &b.CreatedAt, &b.FinishedAt)
	b.Local = b.File != ""
	return b, notFound(err)
}

// CreateBackup records a backup that is starting.
func (s *Store) CreateBackup(ctx context.Context, serviceID, trigger string) (Backup, error) {
	id := ids.New("bak")
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO backups (id, service_id, status, trigger) VALUES (?, ?, ?, ?)`,
		id, serviceID, BackupRunning, trigger); err != nil {
		return Backup{}, err
	}
	return s.GetBackup(ctx, id)
}

// GetBackup returns a backup by ID.
func (s *Store) GetBackup(ctx context.Context, id string) (Backup, error) {
	return scanBackup(s.DB.QueryRowContext(ctx, `SELECT `+backupCols+` FROM backups WHERE id = ?`, id))
}

// ListBackups returns a service's backups, newest first.
func (s *Store) ListBackups(ctx context.Context, serviceID string) ([]Backup, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+backupCols+` FROM backups WHERE service_id = ?
		ORDER BY created_at DESC, rowid DESC`, serviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Backup
	for rows.Next() {
		b, err := scanBackup(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// FinishBackup records a backup's outcome.
func (s *Store) FinishBackup(ctx context.Context, b Backup) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE backups SET status = ?, file = NULLIF(?, ''), size_bytes = ?,
		sha256 = NULLIF(?, ''), remote_key = NULLIF(?, ''), error = NULLIF(?, ''),
		finished_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now') WHERE id = ?`,
		b.Status, b.File, b.SizeBytes, b.SHA256, b.RemoteKey, b.Error, b.ID)
	return err
}

// UpdateBackupLocation changes where a finished backup is stored.
func (s *Store) UpdateBackupLocation(ctx context.Context, id, file, remoteKey string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE backups SET file = NULLIF(?, ''), remote_key = NULLIF(?, '')
		WHERE id = ?`, file, remoteKey, id)
	return err
}

// DeleteBackup removes a backup record.
func (s *Store) DeleteBackup(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM backups WHERE id = ?`, id)
	return oneRow(res, err)
}

// FailRunningBackups marks backups interrupted by a restart as failed.
func (s *Store) FailRunningBackups(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE backups SET status = ?, error = 'interrupted by a parceld restart',
		finished_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now') WHERE status = ?`, BackupFailed, BackupRunning)
	return err
}
