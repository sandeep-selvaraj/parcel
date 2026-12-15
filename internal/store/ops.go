package store

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/ids"
)

// ---- Metrics ----

// Metric scopes.
const (
	ScopeHost    = "host"
	ScopeProject = "project"
	ScopeService = "service"
)

// MetricSample is one measurement of the host, or the sum over a
// project's or database's containers.
type MetricSample struct {
	TS         int64   `json:"ts"` // Unix seconds
	Scope      string  `json:"scope"`
	Ref        string  `json:"ref,omitempty"` // project or service ID
	CPU        float64 `json:"cpu"`           // cores in use
	MemBytes   int64   `json:"mem_bytes"`
	MemLimit   int64   `json:"mem_limit"` // 0 = no limit; host: total RAM
	NetRx      float64 `json:"net_rx"`    // bytes/s
	NetTx      float64 `json:"net_tx"`
	DiskUsed   int64   `json:"disk_used,omitempty"`
	DiskTotal  int64   `json:"disk_total,omitempty"`
	Containers int     `json:"containers"`
	Restarts   int     `json:"restarts"` // since the previous sample
}

// InsertMetrics stores samples in one transaction.
func (s *Store) InsertMetrics(ctx context.Context, samples []MetricSample) error {
	if len(samples) == 0 {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO metrics
		(ts, scope, ref, cpu, mem_bytes, mem_limit, net_rx, net_tx, disk_used, disk_total, containers, restarts)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, m := range samples {
		if _, err := stmt.ExecContext(ctx, m.TS, m.Scope, m.Ref, m.CPU, m.MemBytes, m.MemLimit,
			m.NetRx, m.NetTx, m.DiskUsed, m.DiskTotal, m.Containers, m.Restarts); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// QueryMetrics returns one scope/ref's samples in [from, to), averaged
// into buckets of bucketSec seconds (restarts are summed, limits maxed).
func (s *Store) QueryMetrics(ctx context.Context, scope, ref string, from, to, bucketSec int64) ([]MetricSample, error) {
	if bucketSec < 1 {
		bucketSec = 1
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT (ts / ?) * ?, AVG(cpu), CAST(AVG(mem_bytes) AS INTEGER), MAX(mem_limit),
			AVG(net_rx), AVG(net_tx), CAST(AVG(disk_used) AS INTEGER), MAX(disk_total), MAX(containers), SUM(restarts)
		FROM metrics WHERE scope = ? AND ref = ? AND ts >= ? AND ts < ?
		GROUP BY 1 ORDER BY 1`, bucketSec, bucketSec, scope, ref, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MetricSample
	for rows.Next() {
		m := MetricSample{Scope: scope, Ref: ref}
		if err := rows.Scan(&m.TS, &m.CPU, &m.MemBytes, &m.MemLimit, &m.NetRx, &m.NetTx,
			&m.DiskUsed, &m.DiskTotal, &m.Containers, &m.Restarts); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// LatestMetrics returns the newest sample of every scope/ref recorded
// since the given time.
func (s *Store) LatestMetrics(ctx context.Context, since int64) ([]MetricSample, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT m.ts, m.scope, m.ref, m.cpu, m.mem_bytes, m.mem_limit,
			m.net_rx, m.net_tx, m.disk_used, m.disk_total, m.containers, m.restarts
		FROM metrics m JOIN (SELECT scope, ref, MAX(ts) AS ts FROM metrics WHERE ts >= ? GROUP BY scope, ref) l
			ON m.scope = l.scope AND m.ref = l.ref AND m.ts = l.ts
		ORDER BY m.scope, m.ref`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MetricSample
	for rows.Next() {
		var m MetricSample
		if err := rows.Scan(&m.TS, &m.Scope, &m.Ref, &m.CPU, &m.MemBytes, &m.MemLimit, &m.NetRx, &m.NetTx,
			&m.DiskUsed, &m.DiskTotal, &m.Containers, &m.Restarts); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// PruneMetrics deletes samples older than before (Unix seconds).
func (s *Store) PruneMetrics(ctx context.Context, before int64) (int64, error) {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM metrics WHERE ts < ?`, before)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ---- Alert channels ----

// Alert channel kinds.
const (
	ChannelWebhook = "webhook"
	ChannelDiscord = "discord"
	ChannelSlack   = "slack"
	ChannelEmail   = "email"
)

// AlertChannel is where alerts are sent.
type AlertChannel struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Target    string `json:"-"` // URL or email addresses; secret for webhooks
	CreatedAt string `json:"created_at"`
}

var channelNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// ValidChannelName reports whether name is lowercase letters, digits and
// dashes (up to 40).
func ValidChannelName(name string) bool { return channelNameRE.MatchString(name) }

func channelAAD(id string) []byte { return []byte("alert_channel:" + id + ":target") }

// CreateAlertChannel stores a channel with its target encrypted.
func (s *Store) CreateAlertChannel(ctx context.Context, box Sealer, ch AlertChannel) (AlertChannel, error) {
	if !ValidChannelName(ch.Name) {
		return AlertChannel{}, fmt.Errorf("invalid channel name %q: use lowercase letters, digits and dashes", ch.Name)
	}
	ch.ID = ids.New("ach")
	sealed, err := box.Seal([]byte(ch.Target), channelAAD(ch.ID))
	if err != nil {
		return AlertChannel{}, err
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO alert_channels (id, name, kind, target_enc) VALUES (?, ?, ?, ?)`,
		ch.ID, ch.Name, ch.Kind, sealed)
	if isUniqueErr(err) {
		return AlertChannel{}, fmt.Errorf("channel %s: %w", ch.Name, ErrConflict)
	}
	if err != nil {
		return AlertChannel{}, err
	}
	return s.GetAlertChannel(ctx, box, ch.ID)
}

// GetAlertChannel finds a channel by ID or name.
func (s *Store) GetAlertChannel(ctx context.Context, box Sealer, idOrName string) (AlertChannel, error) {
	chs, err := s.alertChannels(ctx, box, `WHERE id = ? OR name = ?`, idOrName, idOrName)
	if err != nil {
		return AlertChannel{}, err
	}
	if len(chs) == 0 {
		return AlertChannel{}, ErrNotFound
	}
	return chs[0], nil
}

// ListAlertChannels returns all channels by name.
func (s *Store) ListAlertChannels(ctx context.Context, box Sealer) ([]AlertChannel, error) {
	return s.alertChannels(ctx, box, ``)
}

func (s *Store) alertChannels(ctx context.Context, box Sealer, where string, args ...any) ([]AlertChannel, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, name, kind, target_enc, created_at FROM alert_channels `+
		where+` ORDER BY name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AlertChannel
	for rows.Next() {
		var ch AlertChannel
		var sealed []byte
		if err := rows.Scan(&ch.ID, &ch.Name, &ch.Kind, &sealed, &ch.CreatedAt); err != nil {
			return nil, err
		}
		t, err := box.Open(sealed, channelAAD(ch.ID))
		if err != nil {
			return nil, fmt.Errorf("alert channel %s: %w", ch.Name, err)
		}
		ch.Target = string(t)
		out = append(out, ch)
	}
	return out, rows.Err()
}

// DeleteAlertChannel removes a channel by ID or name.
func (s *Store) DeleteAlertChannel(ctx context.Context, idOrName string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM alert_channels WHERE id = ? OR name = ?`, idOrName, idOrName)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---- Alert history ----

// Alert levels.
const (
	LevelCritical = "critical"
	LevelWarning  = "warning"
	LevelResolved = "resolved"
	LevelInfo     = "info"
)

// Alert is one notification Parcel raised.
type Alert struct {
	ID        int64  `json:"id"`
	At        string `json:"at"`
	Event     string `json:"event"`
	Key       string `json:"key"`
	Level     string `json:"level"`
	Title     string `json:"title"`
	Body      string `json:"body,omitempty"`
	Delivered bool   `json:"delivered"`
	Error     string `json:"error,omitempty"`
}

// AddAlert records an alert and returns its ID.
func (s *Store) AddAlert(ctx context.Context, a Alert) (int64, error) {
	res, err := s.DB.ExecContext(ctx, `INSERT INTO alerts (event, key, level, title, body) VALUES (?, ?, ?, ?, ?)`,
		a.Event, a.Key, a.Level, a.Title, a.Body)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// FinishAlert records whether an alert reached every channel.
func (s *Store) FinishAlert(ctx context.Context, id int64, delivered bool, errMsg string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE alerts SET delivered = ?, error = ? WHERE id = ?`, delivered, errMsg, id)
	return err
}

// LastAlert returns the newest alert with key.
func (s *Store) LastAlert(ctx context.Context, key string) (Alert, error) {
	list, err := s.alerts(ctx, `WHERE key = ? ORDER BY id DESC LIMIT 1`, key)
	if err != nil {
		return Alert{}, err
	}
	if len(list) == 0 {
		return Alert{}, ErrNotFound
	}
	return list[0], nil
}

// ListAlerts returns up to limit alerts older than beforeID (0 = newest),
// newest first.
func (s *Store) ListAlerts(ctx context.Context, limit int, beforeID int64) ([]Alert, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if beforeID > 0 {
		return s.alerts(ctx, `WHERE id < ? ORDER BY id DESC LIMIT ?`, beforeID, limit)
	}
	return s.alerts(ctx, `ORDER BY id DESC LIMIT ?`, limit)
}

func (s *Store) alerts(ctx context.Context, tail string, args ...any) ([]Alert, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, at, event, key, level, title, body, delivered, error FROM alerts `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Alert
	for rows.Next() {
		var a Alert
		if err := rows.Scan(&a.ID, &a.At, &a.Event, &a.Key, &a.Level, &a.Title, &a.Body, &a.Delivered, &a.Error); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// PruneAlerts deletes alerts older than cutoff.
func (s *Store) PruneAlerts(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM alerts WHERE at < ?`, TimeString(cutoff))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// AlertedSince reports whether an alert with key (other than a
// "resolved" one) was raised at or after t.
func (s *Store) AlertedSince(ctx context.Context, key string, t time.Time) (bool, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM alerts WHERE key = ? AND level <> 'resolved' AND at >= ?`,
		key, TimeString(t)).Scan(&n)
	return n > 0, err
}

// ---- helpers ----

// KeptImages returns the image references deployments still need: in
// flight, live, or kept for rollback.
func (s *Store) KeptImages(ctx context.Context) (map[string]bool, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT image FROM deployments
		WHERE COALESCE(image, '') <> '' AND (status NOT IN ('ready', 'failed', 'cancelled', 'superseded')
			OR status = 'ready' OR artifact_removed = 0)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var img string
		if err := rows.Scan(&img); err != nil {
			return nil, err
		}
		out[img] = true
	}
	return out, rows.Err()
}

// DeploymentTerminal maps every deployment ID to whether it is finished.
func (s *Store) DeploymentTerminal(ctx context.Context) (map[string]bool, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, status FROM deployments`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id, status string
		if err := rows.Scan(&id, &status); err != nil {
			return nil, err
		}
		out[id] = Terminal(status)
	}
	return out, rows.Err()
}
