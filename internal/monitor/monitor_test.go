package monitor

import (
	"context"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/alerts"
	"github.com/sandeep-selvaraj/parcel/internal/runtime"
	"github.com/sandeep-selvaraj/parcel/internal/secrets"
	"github.com/sandeep-selvaraj/parcel/internal/store"
)

type fakeSource struct {
	mu         sync.Mutex
	containers map[string]*fakeContainer
}

type fakeContainer struct {
	info  runtime.ContainerInfo
	stats runtime.Stats
}

func (f *fakeSource) ListContainers(_ context.Context, labels map[string]string) ([]runtime.ContainerInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []runtime.ContainerInfo
	for _, c := range f.containers {
		out = append(out, c.info)
	}
	return out, nil
}

func (f *fakeSource) InspectContainer(_ context.Context, id string) (runtime.ContainerInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.containers[id]
	if !ok {
		return runtime.ContainerInfo{}, runtime.ErrNotFound
	}
	return c.info, nil
}

func (f *fakeSource) ContainerStats(_ context.Context, id string) (runtime.Stats, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.containers[id].stats, nil
}

func (f *fakeSource) ContainerLogs(context.Context, string, bool, int) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("Error: cannot connect to database\n")), nil
}

type fakeAlerts struct {
	mu     sync.Mutex
	events []alerts.Event
}

func (a *fakeAlerts) Notify(_ context.Context, ev alerts.Event) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, ev)
	return true
}

func (a *fakeAlerts) take() []alerts.Event {
	a.mu.Lock()
	defer a.mu.Unlock()
	ev := a.events
	a.events = nil
	return ev
}

func setup(t *testing.T) (*Monitor, *fakeSource, *fakeAlerts, *store.Store, *HostSample) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	src := &fakeSource{containers: map[string]*fakeContainer{}}
	al := &fakeAlerts{}
	host := &HostSample{NCPU: 4, MemUsed: 1 << 30, MemTotal: 4 << 30, DiskUsed: 10 << 30, DiskTotal: 100 << 30}
	m := &Monitor{
		Store: st, RT: src, Alerts: al, Hostname: "pi",
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		ReadHost: func() HostSample { return *host },
	}
	return m, src, al, st, host
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func TestCollectRatesAndGroups(t *testing.T) {
	ctx := context.Background()
	m, src, _, st, host := setup(t)
	p, _ := st.CreateProject(ctx, store.Project{Name: "web"})
	box, _ := secrets.New(make([]byte, secrets.KeySize))
	sv, _ := st.CreateService(ctx, box, store.Service{Name: "db", Kind: store.KindRedis, Version: "7"}, "pw")

	t0 := time.Unix(1_800_000_000, 0)
	app := func(id string, cpu, rx uint64, at time.Time) *fakeContainer {
		return &fakeContainer{
			info: runtime.ContainerInfo{ID: id, State: "running", Running: true, MemoryLimit: 256 << 20,
				Labels: map[string]string{runtime.LabelManaged: "true", runtime.LabelProject: p.ID}},
			stats: runtime.Stats{Read: at, CPUNanos: cpu, MemBytes: 100 << 20, NetRx: rx, NetTx: rx / 2},
		}
	}
	src.containers["a1"] = app("a1", 0, 0, t0)
	src.containers["a2"] = app("a2", 0, 0, t0) // a preview
	src.containers["db"] = &fakeContainer{
		info: runtime.ContainerInfo{ID: "db", State: "running", Running: true,
			Labels: map[string]string{runtime.LabelManaged: "true", runtime.LabelService: sv.ID}},
		stats: runtime.Stats{Read: t0, MemBytes: 50 << 20},
	}
	src.containers["other"] = &fakeContainer{info: runtime.ContainerInfo{ID: "other", State: "running", Running: true,
		Labels: map[string]string{runtime.LabelManaged: "true"}}}
	src.containers["old"] = app("old", 0, 0, t0)
	src.containers["old"].info.State = "exited"

	host.CPUBusy, host.CPUTotal = 1000, 10000
	if err := m.Collect(ctx, t0); err != nil {
		t.Fatal(err)
	}
	// One minute later: a1 used 30s of CPU (0.5 cores) and got 6 MB.
	t1 := t0.Add(time.Minute)
	src.containers["a1"].stats = runtime.Stats{Read: t1, CPUNanos: 30e9, MemBytes: 120 << 20, NetRx: 6e6, NetTx: 3e6}
	src.containers["a2"].stats.Read = t1
	src.containers["db"].stats.Read = t1
	host.CPUBusy, host.CPUTotal = 1000+500, 10000+1000 // 50% of 4 CPUs
	if err := m.Collect(ctx, t1); err != nil {
		t.Fatal(err)
	}

	latest, err := st.LatestMetrics(ctx, t1.Unix())
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]store.MetricSample{}
	for _, s := range latest {
		by[s.Scope] = s
	}
	if len(latest) != 3 {
		t.Fatalf("latest = %+v", latest)
	}
	if h := by["host"]; !near(h.CPU, 2) || h.MemLimit != 4<<30 || h.DiskTotal != 100<<30 {
		t.Errorf("host = %+v", h)
	}
	if a := by["project"]; a.Ref != p.ID || !near(a.CPU, 0.5) || a.Containers != 2 ||
		a.MemBytes != 220<<20 || a.MemLimit != 512<<20 || !near(a.NetRx, 1e5) || !near(a.NetTx, 5e4) {
		t.Errorf("project = %+v", a)
	}
	if d := by["service"]; d.Ref != sv.ID || d.MemLimit != 0 || d.Containers != 1 {
		t.Errorf("service = %+v (unlimited memory must report 0)", d)
	}

	// Buckets average.
	pts, _ := st.QueryMetrics(ctx, store.ScopeProject, p.ID, t0.Unix(), t1.Unix()+1, 3600)
	if len(pts) != 1 || !near(pts[0].CPU, 0.25) {
		t.Errorf("hourly = %+v", pts)
	}
}

func TestCrashLoopOOMAndResolve(t *testing.T) {
	ctx := context.Background()
	m, src, al, st, _ := setup(t)
	p, _ := st.CreateProject(ctx, store.Project{Name: "web"})
	d, _ := st.CreateDeployment(ctx, store.Deployment{ProjectID: p.ID, Environment: store.EnvProduction, SourceKind: store.SourceUpload})
	c := &fakeContainer{info: runtime.ContainerInfo{ID: "c", State: "running", Running: true, MemoryLimit: 128 << 20,
		Labels: map[string]string{runtime.LabelManaged: "true", runtime.LabelProject: p.ID, runtime.LabelDeployment: d.ID}}}
	src.containers["c"] = c

	now := time.Unix(1_800_000_000, 0)
	tick := func(restarts int, oom bool) []alerts.Event {
		now = now.Add(time.Minute)
		c.info.RestartCount += restarts
		c.info.OOMKilled = oom
		c.info.ExitCode = 1
		if err := m.Collect(ctx, now); err != nil {
			t.Fatal(err)
		}
		return al.take()
	}
	tick(0, false)
	if ev := tick(1, false); len(ev) != 0 {
		t.Fatalf("one restart alerted: %+v", ev)
	}
	tick(1, false)
	ev := tick(1, false)
	if len(ev) != 1 || ev[0].Event != alerts.EventCrashLoop || ev[0].Title != "App web (production) is crash-looping" ||
		!strings.Contains(ev[0].Body, "3 times") || !strings.Contains(ev[0].Body, "cannot connect to database") ||
		ev[0].Link != "/projects/web" {
		t.Fatalf("crash alert = %+v", ev)
	}
	ev = tick(1, true)
	var gotOOM bool
	for _, e := range ev {
		if e.Event == alerts.EventOOM {
			gotOOM = strings.Contains(e.Body, "128.0 MiB limit")
		}
	}
	if !gotOOM {
		t.Fatalf("no OOM alert: %+v", ev)
	}
	// Stable for 15 minutes → resolved, once.
	var resolved []alerts.Event
	for i := 0; i < 20; i++ {
		resolved = append(resolved, tick(0, false)...)
	}
	if len(resolved) != 1 || resolved[0].Level != store.LevelResolved || resolved[0].Key != "crash:project:"+p.ID {
		t.Fatalf("resolution = %+v", resolved)
	}
	// Restarts after a long quiet spell don't carry old counts.
	if ev := tick(1, false); len(ev) != 0 {
		t.Fatalf("fresh restart alerted: %+v", ev)
	}
}

func TestDiskAlert(t *testing.T) {
	ctx := context.Background()
	m, _, al, _, host := setup(t)
	now := time.Unix(1_800_000_000, 0)
	host.DiskUsed = 90 << 30
	m.Collect(ctx, now)
	ev := al.take()
	if len(ev) != 1 || ev[0].Title != "Disk 90% full on pi" || ev[0].Cooldown != 12*time.Hour ||
		!strings.Contains(ev[0].Body, "10.0 GiB free of 100.0 GiB") {
		t.Fatalf("disk alert = %+v", ev)
	}
	host.DiskUsed = 82 << 30 // below 85 but within the 5-point hysteresis
	m.Collect(ctx, now)
	if ev := al.take(); len(ev) != 0 {
		t.Fatalf("flapped: %+v", ev)
	}
	host.DiskUsed = 70 << 30
	m.Collect(ctx, now)
	if ev := al.take(); len(ev) != 1 || ev[0].Level != store.LevelResolved {
		t.Fatalf("resolution = %+v", ev)
	}
}

func TestReadProc(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "stat"), []byte(
		"cpu  100 0 50 800 50 0 0 0 0 0\ncpu0 50 0 25 400 25 0 0 0 0 0\ncpu1 50 0 25 400 25 0 0 0 0 0\nintr 1\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "meminfo"), []byte(
		"MemTotal:        4000 kB\nMemFree:          500 kB\nMemAvailable:    1000 kB\n"), 0o644)
	h := ReadHost(dir, dir)
	if h.CPUBusy != 150 || h.CPUTotal != 1000 || h.NCPU != 2 {
		t.Errorf("cpu = %d/%d on %d", h.CPUBusy, h.CPUTotal, h.NCPU)
	}
	if h.MemUsed != 3000*1024 || h.MemTotal != 4000*1024 {
		t.Errorf("mem = %d/%d", h.MemUsed, h.MemTotal)
	}
	if h.DiskTotal == 0 || h.DiskUsed > h.DiskTotal {
		t.Errorf("disk = %d/%d", h.DiskUsed, h.DiskTotal)
	}
	if h := ReadHost(filepath.Join(dir, "missing"), dir); h.CPUTotal != 0 || h.MemTotal != 0 {
		t.Errorf("missing /proc = %+v", h)
	}
}
