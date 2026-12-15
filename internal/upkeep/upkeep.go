// Package upkeep keeps a long-running server tidy: it removes images and
// files no deployment needs any more, trims the build cache, and expires
// old metrics, alerts and audit entries.
//
// It only touches what Parcel created: images tagged parcel/*, dangling
// images labelled dev.parcel.managed, and its own data directories.
// Database volumes are never deleted automatically; orphaned ones are
// reported so a person can decide.
package upkeep

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/runtime"
	"github.com/sandeep-selvaraj/parcel/internal/store"
)

// Docker is the subset of runtime.Docker upkeep uses.
type Docker interface {
	ListImages(ctx context.Context, pattern string) ([]runtime.Image, error)
	RemoveImage(ctx context.Context, ref string) error
	PruneImages(ctx context.Context, label string) (uint64, error)
	PruneBuildCache(ctx context.Context, olderThan time.Duration) (uint64, error)
	ListVolumes(ctx context.Context, prefix string) ([]string, error)
}

// Retention defaults.
const (
	DefaultMetrics    = 7 * 24 * time.Hour
	DefaultAlerts     = 90 * 24 * time.Hour
	DefaultAudit      = 365 * 24 * time.Hour
	DefaultBuildCache = 7 * 24 * time.Hour
	// Images and files younger than this are left alone: they may belong
	// to a build that hasn't been recorded yet.
	minAge = time.Hour
)

// Janitor runs the clean-up.
type Janitor struct {
	Store     *store.Store
	Docker    Docker
	LogDir    string
	SourceDir string
	Log       *slog.Logger

	Metrics, Alerts, Audit, BuildCache time.Duration // retention; 0 = default

	mu      sync.Mutex // one run at a time
	lastMu  sync.Mutex
	last    *Report
	running bool
}

// Report says what a run did.
type Report struct {
	StartedAt      string   `json:"started_at"`
	FinishedAt     string   `json:"finished_at"`
	ImagesRemoved  []string `json:"images_removed"`
	BytesReclaimed uint64   `json:"bytes_reclaimed"`
	FilesRemoved   int      `json:"files_removed"`
	MetricsRows    int64    `json:"metrics_rows"`
	AlertRows      int64    `json:"alert_rows"`
	AuditRows      int64    `json:"audit_rows"`
	// OrphanVolumes are database volumes with no database: probably left
	// by a failed delete. Remove them by hand if the data isn't needed.
	OrphanVolumes []string `json:"orphan_volumes"`
	Errors        []string `json:"errors"`
}

func or(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// Loop runs upkeep after delay, then every interval, until ctx ends.
func (j *Janitor) Loop(ctx context.Context, delay, interval time.Duration) {
	t := time.NewTimer(delay)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		r := j.Run(ctx, time.Now())
		j.Log.Info("upkeep done", "images_removed", len(r.ImagesRemoved), "reclaimed", r.BytesReclaimed,
			"files_removed", r.FilesRemoved, "errors", len(r.Errors))
		for _, v := range r.OrphanVolumes {
			j.Log.Warn("database volume has no database; remove it with `docker volume rm` if unneeded", "volume", v)
		}
		t.Reset(interval)
	}
}

// Last returns the most recent report, or nil.
func (j *Janitor) Last() *Report {
	j.lastMu.Lock()
	defer j.lastMu.Unlock()
	return j.last
}

// Running reports whether a run is in progress.
func (j *Janitor) Running() bool {
	j.lastMu.Lock()
	defer j.lastMu.Unlock()
	return j.running
}

// Run cleans up once.
func (j *Janitor) Run(ctx context.Context, now time.Time) Report {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.lastMu.Lock()
	j.running = true
	j.lastMu.Unlock()

	r := Report{StartedAt: store.TimeString(now), ImagesRemoved: []string{}, OrphanVolumes: []string{}, Errors: []string{}}
	fail := func(what string, err error) {
		if err != nil && ctx.Err() == nil {
			r.Errors = append(r.Errors, what+": "+err.Error())
		}
	}

	if j.Docker != nil {
		fail("images", j.images(ctx, now, &r))
		n, err := j.Docker.PruneImages(ctx, runtime.LabelManaged)
		r.BytesReclaimed += n
		fail("dangling images", err)
		n, err = j.Docker.PruneBuildCache(ctx, or(j.BuildCache, DefaultBuildCache))
		r.BytesReclaimed += n
		fail("build cache", err)
		fail("volumes", j.volumes(ctx, &r))
	}
	fail("files", j.files(ctx, now, &r))

	var err error
	r.MetricsRows, err = j.Store.PruneMetrics(ctx, now.Add(-or(j.Metrics, DefaultMetrics)).Unix())
	fail("metrics", err)
	r.AlertRows, err = j.Store.PruneAlerts(ctx, now.Add(-or(j.Alerts, DefaultAlerts)))
	fail("alerts", err)
	r.AuditRows, err = j.Store.PruneAudit(ctx, now.Add(-or(j.Audit, DefaultAudit)))
	fail("audit log", err)

	r.FinishedAt = store.TimeString(time.Now())
	j.lastMu.Lock()
	j.last, j.running = &r, false
	j.lastMu.Unlock()
	return r
}

// images removes parcel/* tags no deployment refers to (left behind when
// a project is deleted, or by a crash between build and record).
func (j *Janitor) images(ctx context.Context, now time.Time, r *Report) error {
	keep, err := j.Store.KeptImages(ctx)
	if err != nil {
		return err
	}
	imgs, err := j.Docker.ListImages(ctx, "parcel/*")
	if err != nil {
		return err
	}
	var errs []string
	for _, im := range imgs {
		if now.Sub(im.Created) < minAge {
			continue
		}
		removedAll := len(im.Tags) > 0
		for _, tag := range im.Tags {
			if !strings.HasPrefix(tag, "parcel/") || keep[tag] {
				removedAll = false
				continue
			}
			if err := j.Docker.RemoveImage(ctx, tag); err != nil {
				// Usually "in use by a container": leave it.
				errs = append(errs, tag+": "+err.Error())
				removedAll = false
				continue
			}
			r.ImagesRemoved = append(r.ImagesRemoved, tag)
		}
		if removedAll {
			r.BytesReclaimed += uint64(im.Size)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

func (j *Janitor) volumes(ctx context.Context, r *Report) error {
	vols, err := j.Docker.ListVolumes(ctx, "parcel-svc-")
	if err != nil {
		return err
	}
	svcs, err := j.Store.ListServices(ctx)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, sv := range svcs {
		have["parcel-svc-"+sv.Name+"-data"] = true
	}
	for _, v := range vols {
		if !have[v] {
			r.OrphanVolumes = append(r.OrphanVolumes, v)
		}
	}
	return nil
}

// files removes build logs of deleted deployments and source uploads
// that outlived their build (after a crash).
func (j *Janitor) files(ctx context.Context, now time.Time, r *Report) error {
	terminal, err := j.Store.DeploymentTerminal(ctx)
	if err != nil {
		return err
	}
	sweep := func(dir string, idOf func(name string) (string, bool), stale func(id string, known, done bool) bool) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			id, ok := idOf(e.Name())
			if !ok || e.IsDir() {
				continue
			}
			info, err := e.Info()
			if err != nil || now.Sub(info.ModTime()) < minAge {
				continue
			}
			done, known := terminal[id]
			if stale(id, known, done) && os.Remove(filepath.Join(dir, e.Name())) == nil {
				r.FilesRemoved++
			}
		}
	}
	if j.LogDir != "" {
		sweep(j.LogDir, func(name string) (string, bool) {
			name = strings.TrimSuffix(name, ".done")
			id, ok := strings.CutSuffix(name, ".log")
			return id, ok
		}, func(_ string, known, _ bool) bool { return !known })
	}
	if j.SourceDir != "" {
		sweep(j.SourceDir, func(name string) (string, bool) {
			return strings.CutSuffix(name, ".tar.gz")
		}, func(_ string, known, done bool) bool { return !known || done })
	}
	return nil
}
