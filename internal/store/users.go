package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/ids"
)

// Roles. Owners can do everything; members can't manage users, alert
// channels or server settings, read the audit log, or delete databases.
const (
	RoleOwner  = "owner"
	RoleMember = "member"
)

// ErrLastOwner is returned when a change would leave no owner.
var ErrLastOwner = errors.New("this is the only owner; make someone else an owner first")

// ValidRole reports whether r is a known role.
func ValidRole(r string) bool { return r == RoleOwner || r == RoleMember }

// UserSummary is a user with token activity, for listings.
type UserSummary struct {
	User
	CreatedAt  string `json:"created_at"`
	Tokens     int    `json:"tokens"`
	LastUsedAt string `json:"last_used_at,omitempty"`
}

// CreateUser adds a user. It returns ErrConflict if the email is taken.
func (s *Store) CreateUser(ctx context.Context, email, role string) (User, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || !strings.Contains(email, "@") || len(email) > 254 {
		return User{}, fmt.Errorf("invalid email %q", email)
	}
	if !ValidRole(role) {
		return User{}, fmt.Errorf("invalid role %q: use owner or member", role)
	}
	u := User{ID: ids.New("usr"), Email: email, Role: role}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO users (id, email, password_hash, role) VALUES (?, ?, '!', ?)`,
		u.ID, u.Email, u.Role)
	if isUniqueErr(err) {
		return User{}, fmt.Errorf("user %s: %w", email, ErrConflict)
	}
	return u, err
}

// GetUser finds a user by ID or email.
func (s *Store) GetUser(ctx context.Context, idOrEmail string) (User, error) {
	var u User
	err := s.DB.QueryRowContext(ctx, `SELECT id, email, role FROM users WHERE id = ? OR email = ?`,
		idOrEmail, strings.ToLower(idOrEmail)).Scan(&u.ID, &u.Email, &u.Role)
	return u, notFound(err)
}

// ListUsers returns all users, oldest first.
func (s *Store) ListUsers(ctx context.Context) ([]UserSummary, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT u.id, u.email, u.role, u.created_at,
			COUNT(t.id), MAX(t.last_used_at)
		FROM users u LEFT JOIN api_tokens t ON t.user_id = u.id
		GROUP BY u.id ORDER BY u.created_at, u.rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UserSummary
	for rows.Next() {
		var u UserSummary
		var last sql.NullString
		if err := rows.Scan(&u.ID, &u.Email, &u.Role, &u.CreatedAt, &u.Tokens, &last); err != nil {
			return nil, err
		}
		u.LastUsedAt = last.String
		out = append(out, u)
	}
	return out, rows.Err()
}

// SetUserRole changes a user's role, refusing to demote the last owner.
func (s *Store) SetUserRole(ctx context.Context, id, role string) error {
	if !ValidRole(role) {
		return fmt.Errorf("invalid role %q: use owner or member", role)
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE users SET role = ? WHERE id = ?
		AND NOT (role = 'owner' AND ? <> 'owner' AND (SELECT COUNT(*) FROM users WHERE role = 'owner') <= 1)`,
		role, id, role)
	if err != nil {
		return err
	}
	return s.lastOwnerOrMissing(ctx, res, id)
}

// DeleteUser removes a user and their tokens, refusing to remove the
// last owner.
func (s *Store) DeleteUser(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM users WHERE id = ?
		AND NOT (role = 'owner' AND (SELECT COUNT(*) FROM users WHERE role = 'owner') <= 1)`, id)
	if err != nil {
		return err
	}
	return s.lastOwnerOrMissing(ctx, res, id)
}

func (s *Store) lastOwnerOrMissing(ctx context.Context, res sql.Result, id string) error {
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	if _, err := s.GetUser(ctx, id); err != nil {
		return err
	}
	return ErrLastOwner
}

// Token is an API token's metadata (never the token itself).
type Token struct {
	ID         string `json:"id"`
	UserID     string `json:"user_id"`
	Name       string `json:"name"`
	CreatedAt  string `json:"created_at"`
	LastUsedAt string `json:"last_used_at,omitempty"`
}

// ListTokens returns a user's tokens, newest first.
func (s *Store) ListTokens(ctx context.Context, userID string) ([]Token, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, user_id, name, created_at, last_used_at
		FROM api_tokens WHERE user_id = ? ORDER BY created_at DESC, rowid DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Token
	for rows.Next() {
		var t Token
		var last sql.NullString
		if err := rows.Scan(&t.ID, &t.UserID, &t.Name, &t.CreatedAt, &last); err != nil {
			return nil, err
		}
		t.LastUsedAt = last.String
		out = append(out, t)
	}
	return out, rows.Err()
}

// DeleteToken revokes one of userID's tokens.
func (s *Store) DeleteToken(ctx context.Context, userID, id string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM api_tokens WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// TokenIDForToken returns the ID of a plaintext token (so a client can
// tell which of its tokens is the one in use).
func (s *Store) TokenIDForToken(ctx context.Context, token string) (string, error) {
	var id string
	err := s.DB.QueryRowContext(ctx, `SELECT id FROM api_tokens WHERE token_hash = ?`, hashToken(token)).Scan(&id)
	return id, notFound(err)
}

// ---- Audit log ----

// AuditEntry records one change made through the API (or on the server).
type AuditEntry struct {
	ID         int64  `json:"id"`
	At         string `json:"at"`
	ActorID    string `json:"actor_id,omitempty"`
	Actor      string `json:"actor"`
	Action     string `json:"action"`
	Target     string `json:"target,omitempty"`
	Status     int    `json:"status,omitempty"`
	RemoteAddr string `json:"remote_addr,omitempty"`
}

// AddAudit appends an entry.
func (s *Store) AddAudit(ctx context.Context, e AuditEntry) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO audit_log (actor_id, actor, action, target, status, remote_addr)
		VALUES (?, ?, ?, ?, ?, ?)`, e.ActorID, e.Actor, e.Action, e.Target, e.Status, e.RemoteAddr)
	return err
}

// ListAudit returns up to limit entries older than beforeID (0 = newest),
// newest first.
func (s *Store) ListAudit(ctx context.Context, limit int, beforeID int64) ([]AuditEntry, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `SELECT id, at, actor_id, actor, action, target, status, remote_addr FROM audit_log`
	args := []any{}
	if beforeID > 0 {
		q += ` WHERE id < ?`
		args = append(args, beforeID)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		if err := rows.Scan(&e.ID, &e.At, &e.ActorID, &e.Actor, &e.Action, &e.Target, &e.Status, &e.RemoteAddr); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// PruneAudit deletes entries older than cutoff and returns how many.
func (s *Store) PruneAudit(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM audit_log WHERE at < ?`, TimeString(cutoff))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// TimeString formats t the way the database stores timestamps, so
// string comparisons order correctly.
func TimeString(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
