// Package monitor samples resource usage (per project, per database and
// for the host) into the metrics table, and raises alerts when a
// container crash-loops or runs out of memory, or the disk fills up.
package monitor

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/alerts"
	"github.com/sandeep-selvaraj/parcel/internal/runtime"
	"github.com/sandeep-selvaraj/parcel/internal/store"
)

// Source is the container engine (implemented by runtime.Docker).
type Source interface {
	ListContainers(ctx context.Context, labels map[string]string) ([]runtime.ContainerInfo, error)
	InspectContainer(ctx context.Context, id string) (runtime.ContainerInfo, error)
	ContainerStats(ctx context.Context, id string) (runtime.Stats, error)
	ContainerLogs(ctx context.Context, id string, follow bool, tail int) (io.ReadCloser, error)
}

// Alerter raises alerts (implemented by alerts.Notifier).
type Alerter interface {
	Notify(ctx context.Context, ev alerts.Event) bool
}

// Crash-loop detection: this many restarts within the window alerts; the
// alert resolves once the container has run without restarting for
// stableAfter.
const (
	crashRestarts = 3
	crashWindow   = 10 * time.Minute
	stableAfter   = 15 * time.Minute
)

// Monitor samples metrics every Interval.
type Monitor struct {
	Store  *store.Store
	RT     Source
	Alerts Alerter // nil disables alerts
	// ProcDir is /proc; DataDir picks the filesystem whose usage is
	// tracked (and alerted on).
	ProcDir, DataDir string
	// DiskAlertPercent alerts when the data disk is fuller (default 85).
	DiskAlertPercent float64
	Hostname         string
	Log              *slog.Logger
	// ReadHost overrides host sampling (tests).
	ReadHost func() HostSample

	mu       sync.Mutex
	prev     map[string]runtime.Stats // by container ID
	restarts map[string]int           // last seen RestartCount, by container ID
	host     HostSample
	hostAt   time.Time
	crashes  map[string]*crashState // by group key
	diskHigh bool
}

type crashState struct {
	times    []time.Time // restarts within crashWindow
	alerting bool
	last     time.Time // most recent restart
}

// group is the project or database a container belongs to.
type group struct {
	scope, ref string
}

func (g group) key() string { return g.scope + ":" + g.ref }

// Run samples every interval until ctx is cancelled.
func (m *Monitor) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := m.Collect(ctx, time.Now()); err != nil && ctx.Err() == nil {
			m.Log.Warn("collect metrics", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Collect takes one sample of everything and stores it.
func (m *Monitor) Collect(ctx context.Context, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.prev == nil {
		m.prev, m.restarts, m.crashes = map[string]runtime.Stats{}, map[string]int{}, map[string]*crashState{}
	}

	samples := []store.MetricSample{m.hostSample(ctx, now)}

	list, err := m.RT.ListContainers(ctx, map[string]string{runtime.LabelManaged: "true"})
	if err != nil {
		if err := m.Store.InsertMetrics(ctx, samples); err != nil {
			return err
		}
		return fmt.Errorf("list containers: %w", err)
	}
	groups := map[group]*store.MetricSample{}
	unlimited := map[group]bool{}
	seen := map[string]bool{}
	for _, c := range list {
		g, ok := groupOf(c)
		if !ok || (c.State != "running" && c.State != "restarting") {
			continue
		}
		seen[c.ID] = true
		info, err := m.RT.InspectContainer(ctx, c.ID)
		if err != nil {
			continue // removed in the meantime
		}
		s := groups[g]
		if s == nil {
			s = &store.MetricSample{TS: now.Unix(), Scope: g.scope, Ref: g.ref}
			groups[g] = s
		}
		s.Containers++

		if prev, known := m.restarts[c.ID]; known && info.RestartCount > prev {
			n := info.RestartCount - prev
			s.Restarts += n
			m.noteRestarts(ctx, g, c.ID, info, n, now)
		}
		m.restarts[c.ID] = info.RestartCount

		if info.MemoryLimit > 0 {
			s.MemLimit += info.MemoryLimit
		} else {
			unlimited[g] = true
		}
		if !info.Running {
			continue
		}
		st, err := m.RT.ContainerStats(ctx, c.ID)
		if err != nil {
			continue
		}
		s.MemBytes += int64(st.MemBytes)
		if prev, ok := m.prev[c.ID]; ok && st.CPUNanos >= prev.CPUNanos {
			secs := st.Read.Sub(prev.Read).Seconds()
			if secs <= 0 {
				secs = 0
			}
			if secs > 0 {
				s.CPU += float64(st.CPUNanos-prev.CPUNanos) / 1e9 / secs
				s.NetRx += rate(st.NetRx, prev.NetRx, secs)
				s.NetTx += rate(st.NetTx, prev.NetTx, secs)
			}
		}
		m.prev[c.ID] = st
	}
	// Forget containers that are gone.
	for id := range m.prev {
		if !seen[id] {
			delete(m.prev, id)
		}
	}
	for id := range m.restarts {
		if !seen[id] {
			delete(m.restarts, id)
		}
	}
	keys := make([]group, 0, len(groups))
	for g := range groups {
		keys = append(keys, g)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].key() < keys[j].key() })
	for _, g := range keys {
		s := groups[g]
		if unlimited[g] {
			s.MemLimit = 0
		}
		samples = append(samples, *s)
	}
	m.resolveCrashes(ctx, groups, now)
	return m.Store.InsertMetrics(ctx, samples)
}

func rate(cur, prev uint64, secs float64) float64 {
	if cur < prev { // counter reset (container restarted)
		return 0
	}
	return float64(cur-prev) / secs
}

func groupOf(c runtime.ContainerInfo) (group, bool) {
	if id := c.Labels[runtime.LabelService]; id != "" {
		return group{store.ScopeService, id}, true
	}
	if id := c.Labels[runtime.LabelProject]; id != "" {
		return group{store.ScopeProject, id}, true
	}
	return group{}, false
}

func (m *Monitor) hostSample(ctx context.Context, now time.Time) store.MetricSample {
	var h HostSample
	if m.ReadHost != nil {
		h = m.ReadHost()
	} else {
		proc := m.ProcDir
		if proc == "" {
			proc = "/proc"
		}
		h = ReadHost(proc, m.DataDir)
	}
	s := store.MetricSample{
		TS: now.Unix(), Scope: store.ScopeHost,
		MemBytes: int64(h.MemUsed), MemLimit: int64(h.MemTotal),
		DiskUsed: int64(h.DiskUsed), DiskTotal: int64(h.DiskTotal),
	}
	if m.host.CPUTotal > 0 && h.CPUTotal > m.host.CPUTotal && h.CPUBusy >= m.host.CPUBusy {
		s.CPU = float64(h.CPUBusy-m.host.CPUBusy) / float64(h.CPUTotal-m.host.CPUTotal) * float64(h.NCPU)
	}
	m.host, m.hostAt = h, now
	m.checkDisk(ctx, h)
	return s
}

func (m *Monitor) checkDisk(ctx context.Context, h HostSample) {
	if m.Alerts == nil || h.DiskTotal == 0 {
		return
	}
	limit := m.DiskAlertPercent
	if limit <= 0 {
		limit = 85
	}
	pct := float64(h.DiskUsed) / float64(h.DiskTotal) * 100
	where := ""
	if m.Hostname != "" {
		where = " on " + m.Hostname
	}
	switch {
	case pct >= limit:
		m.diskHigh = true
		m.Alerts.Notify(ctx, alerts.Event{
			Event: alerts.EventDiskFull, Key: "disk", Level: store.LevelCritical,
			Title: fmt.Sprintf("Disk %.0f%% full%s", pct, where),
			Body: fmt.Sprintf("%s free of %s. When the disk fills, builds, deploys and database writes fail.\n"+
				"Free space with `parcel system prune` (old images and build cache), or keep fewer deployments "+
				"for rollback (PARCEL_KEEP_DEPLOYMENTS).", bytesText(h.DiskTotal-h.DiskUsed), bytesText(h.DiskTotal)),
			Link:     "/server",
			Cooldown: 12 * time.Hour,
		})
	case m.diskHigh && pct < limit-5:
		m.diskHigh = false
		m.Alerts.Notify(ctx, alerts.Event{
			Event: alerts.EventDiskFull, Key: "disk", Level: store.LevelResolved,
			Title: fmt.Sprintf("Disk back to %.0f%% full%s", pct, where),
		})
	}
}

// noteRestarts records n restarts of a container and alerts on crash
// loops and out-of-memory kills.
func (m *Monitor) noteRestarts(ctx context.Context, g group, containerID string, info runtime.ContainerInfo, n int, now time.Time) {
	cs := m.crashes[g.key()]
	if cs == nil {
		cs = &crashState{}
		m.crashes[g.key()] = cs
	}
	for i := 0; i < n; i++ {
		cs.times = append(cs.times, now)
	}
	cs.last = now
	kept := cs.times[:0]
	for _, t := range cs.times {
		if now.Sub(t) <= crashWindow {
			kept = append(kept, t)
		}
	}
	cs.times = kept
	if m.Alerts == nil {
		return
	}
	name, link := m.describe(ctx, g, info)
	if info.OOMKilled {
		limit := "the host's memory"
		if info.MemoryLimit > 0 {
			limit = "its " + bytesText(uint64(info.MemoryLimit)) + " limit"
		}
		m.Alerts.Notify(ctx, alerts.Event{
			Event: alerts.EventOOM, Key: "oom:" + g.key(), Level: store.LevelCritical,
			Title: fmt.Sprintf("%s ran out of memory and was restarted", name),
			Body:  fmt.Sprintf("The kernel killed it for using more than %s. Raise the limit or reduce its memory use.", limit),
			Link:  link,
		})
	}
	if len(cs.times) >= crashRestarts {
		cs.alerting = true
		body := fmt.Sprintf("Restarted %d times in the last %d minutes (exit code %d).", len(cs.times),
			int(crashWindow.Minutes()), info.ExitCode)
		if tail := m.logTail(ctx, containerID, 15); tail != "" {
			body += "\nLast output:\n" + tail
		}
		m.Alerts.Notify(ctx, alerts.Event{
			Event: alerts.EventCrashLoop, Key: "crash:" + g.key(), Level: store.LevelCritical,
			Title: name + " is crash-looping", Body: body, Link: link,
		})
	}
}

func (m *Monitor) resolveCrashes(ctx context.Context, running map[group]*store.MetricSample, now time.Time) {
	for key, cs := range m.crashes {
		if !cs.alerting || now.Sub(cs.last) < stableAfter {
			if !cs.alerting && now.Sub(cs.last) > crashWindow {
				delete(m.crashes, key)
			}
			continue
		}
		scope, ref, _ := strings.Cut(key, ":")
		g := group{scope, ref}
		delete(m.crashes, key)
		if _, ok := running[g]; !ok || m.Alerts == nil {
			continue // gone (deleted, or replaced by a deploy)
		}
		name, link := m.describe(ctx, g, runtime.ContainerInfo{})
		m.Alerts.Notify(ctx, alerts.Event{
			Event: alerts.EventCrashLoop, Key: "crash:" + key, Level: store.LevelResolved,
			Title: name + " is running again", Body: fmt.Sprintf("No restarts for %d minutes.", int(stableAfter.Minutes())),
			Link: link,
		})
	}
}

// describe names a group for people, e.g. "App web (production)".
func (m *Monitor) describe(ctx context.Context, g group, info runtime.ContainerInfo) (name, link string) {
	switch g.scope {
	case store.ScopeService:
		if sv, err := m.Store.GetService(ctx, g.ref); err == nil {
			return "Database " + sv.Name, "/databases/" + sv.Name
		}
		return "Database " + g.ref, "/databases"
	default:
		p, err := m.Store.GetProject(ctx, g.ref)
		if err != nil {
			return "App " + g.ref, "/"
		}
		env := ""
		if id := info.Labels[runtime.LabelDeployment]; id != "" {
			if d, err := m.Store.GetDeployment(ctx, id); err == nil {
				env = " (" + d.Environment + ")"
				if d.PreviewKey != "" {
					env = " (preview " + d.PreviewKey + ")"
				}
			}
		}
		return "App " + p.Name + env, "/projects/" + p.Name
	}
}

func (m *Monitor) logTail(ctx context.Context, id string, n int) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rc, err := m.RT.ContainerLogs(ctx, id, false, n)
	if err != nil {
		return ""
	}
	defer rc.Close()
	var lines []string
	sc := bufio.NewScanner(io.LimitReader(rc, 16<<10))
	for sc.Scan() {
		line := sc.Text()
		if len(line) > 300 {
			line = line[:300] + "…"
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func bytesText(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

// Hostname returns the machine's name for alert titles.
func Hostname() string {
	h, _ := os.Hostname()
	return h
}
