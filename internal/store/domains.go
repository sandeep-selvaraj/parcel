package store

import (
	"context"
	"fmt"
	"net"
	"regexp"
	"strings"
)

// Domain is a custom hostname routed to a project's production deployment
// once its DNS points at this server.
type Domain struct {
	Hostname      string `json:"hostname"`
	ProjectID     string `json:"project_id"`
	Verified      bool   `json:"verified"`
	VerifiedAt    string `json:"verified_at,omitempty"`
	LastCheckedAt string `json:"last_checked_at,omitempty"`
	LastError     string `json:"last_error,omitempty"`
	CreatedAt     string `json:"created_at"`
}

var labelRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// NormalizeHostname lowercases h and checks it is a plain DNS name with at
// least two labels (no wildcards, ports, IPs or trailing dot).
func NormalizeHostname(h string) (string, error) {
	h = strings.ToLower(strings.TrimSpace(h))
	h = strings.TrimSuffix(h, ".")
	if h == "" || len(h) > 253 {
		return "", fmt.Errorf("invalid hostname %q", h)
	}
	if net.ParseIP(h) != nil {
		return "", fmt.Errorf("%q is an IP address; use a domain name", h)
	}
	labels := strings.Split(h, ".")
	if len(labels) < 2 {
		return "", fmt.Errorf("%q needs a domain, e.g. www.example.com", h)
	}
	for _, l := range labels {
		if !labelRE.MatchString(l) {
			return "", fmt.Errorf("invalid hostname %q", h)
		}
	}
	return h, nil
}

const domainCols = `hostname, project_id, verified, COALESCE(verified_at, ''), COALESCE(last_checked_at, ''),
	COALESCE(last_error, ''), created_at`

func scanDomain(row interface{ Scan(...any) error }) (Domain, error) {
	var d Domain
	err := row.Scan(&d.Hostname, &d.ProjectID, &d.Verified, &d.VerifiedAt, &d.LastCheckedAt, &d.LastError, &d.CreatedAt)
	return d, err
}

// AddDomain attaches an (unverified) hostname to a project.
func (s *Store) AddDomain(ctx context.Context, projectID, hostname string) (Domain, error) {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO domains (hostname, project_id) VALUES (?, ?)`, hostname, projectID)
	if isUniqueErr(err) {
		return Domain{}, fmt.Errorf("domain %s is already attached to a project: %w", hostname, ErrConflict)
	}
	if err != nil {
		return Domain{}, err
	}
	return s.GetDomain(ctx, hostname)
}

// GetDomain returns one domain.
func (s *Store) GetDomain(ctx context.Context, hostname string) (Domain, error) {
	d, err := scanDomain(s.DB.QueryRowContext(ctx, `SELECT `+domainCols+` FROM domains WHERE hostname = ?`, hostname))
	return d, notFound(err)
}

// ListDomains returns a project's domains, or all domains if projectID is "".
func (s *Store) ListDomains(ctx context.Context, projectID string) ([]Domain, error) {
	q := `SELECT ` + domainCols + ` FROM domains`
	var args []any
	if projectID != "" {
		q += ` WHERE project_id = ?`
		args = append(args, projectID)
	}
	rows, err := s.DB.QueryContext(ctx, q+` ORDER BY hostname`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Domain
	for rows.Next() {
		d, err := scanDomain(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// RecordDomainCheck stores the outcome of a DNS verification attempt.
// A failed check never un-verifies a domain that was verified before (a
// DNS blip shouldn't take a live site down).
func (s *Store) RecordDomainCheck(ctx context.Context, hostname string, ok bool, checkErr string) error {
	if ok {
		_, err := s.DB.ExecContext(ctx, `UPDATE domains SET verified = 1,
			verified_at = COALESCE(verified_at, `+nowExpr+`), last_checked_at = `+nowExpr+`, last_error = NULL
			WHERE hostname = ?`, hostname)
		return err
	}
	_, err := s.DB.ExecContext(ctx, `UPDATE domains SET last_checked_at = `+nowExpr+`, last_error = ?
		WHERE hostname = ?`, checkErr, hostname)
	return err
}

// DeleteDomain detaches a hostname from a project.
func (s *Store) DeleteDomain(ctx context.Context, projectID, hostname string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM domains WHERE project_id = ? AND hostname = ?`, projectID, hostname)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
