package services

import (
	"context"
	"errors"
	"github.com/sandeep-selvaraj/parcel/internal/alerts"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/runtime"
	"github.com/sandeep-selvaraj/parcel/internal/secrets"
	"github.com/sandeep-selvaraj/parcel/internal/store"
)

// fakeRT simulates the container engine and the database tools: dump
// commands write a file into the mounted /backups directory, restores
// record which file they loaded.
type fakeRT struct {
	runtime.Runtime
	mu         sync.Mutex
	running    map[string]runtime.ContainerSpec
	volumes    map[string]bool
	restored   []string
	failDumps  bool
	notReadyN  int // probes that fail before the server is "up"
	removedVol []string
}

func newFakeRT() *fakeRT {
	return &fakeRT{running: map[string]runtime.ContainerSpec{}, volumes: map[string]bool{}}
}

func (f *fakeRT) PullImage(context.Context, string) error     { return nil }
func (f *fakeRT) EnsureNetwork(context.Context, string) error { return nil }

func (f *fakeRT) RunContainer(_ context.Context, spec runtime.ContainerSpec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.running[spec.Name] = spec
	for _, v := range spec.Volumes {
		f.volumes[strings.SplitN(v, ":", 2)[0]] = true
	}
	return "cid-" + spec.Name, nil
}

func (f *fakeRT) InspectContainer(_ context.Context, id string) (runtime.ContainerInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.running[strings.TrimPrefix(id, "cid-")]; !ok {
		return runtime.ContainerInfo{}, runtime.ErrNotFound
	}
	return runtime.ContainerInfo{ID: id, Running: true, State: "running"}, nil
}

func (f *fakeRT) StopContainer(context.Context, string, int) error { return nil }

func (f *fakeRT) RemoveContainer(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.running, strings.TrimPrefix(id, "cid-"))
	return nil
}

func (f *fakeRT) RemoveVolume(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.volumes, name)
	f.removedVol = append(f.removedVol, name)
	return nil
}

func hostDir(spec runtime.ContainerSpec, mount string) string {
	for _, v := range spec.Volumes {
		parts := strings.Split(v, ":")
		if len(parts) >= 2 && parts[1] == mount {
			return parts[0]
		}
	}
	return ""
}

func (f *fakeRT) RunOnce(_ context.Context, spec runtime.ContainerSpec) (runtime.RunResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cmd := strings.Join(spec.Cmd, " ")
	envs := strings.Join(spec.Env, " ")
	switch {
	case strings.HasPrefix(cmd, "psql") || strings.HasPrefix(cmd, "redis-cli -h parcel-svc-cache --no-auth-warning ping"):
		if f.notReadyN > 0 {
			f.notReadyN--
			return runtime.RunResult{ExitCode: 2, Output: "connection refused"}, nil
		}
		return runtime.RunResult{Output: "1\nPONG\n"}, nil
	case strings.HasPrefix(cmd, "pg_dump") || strings.Contains(cmd, "--rdb"):
		if f.failDumps {
			return runtime.RunResult{ExitCode: 1, Output: "pg_dump: error: connection failed"}, nil
		}
		file := spec.Cmd[len(spec.Cmd)-1]
		if spec.User == "" {
			return runtime.RunResult{ExitCode: 1, Output: "dump must run as parceld's user"}, nil
		}
		dir := hostDir(spec, "/backups")
		return runtime.RunResult{}, os.WriteFile(filepath.Join(dir, filepath.Base(file)), []byte("dump of "+envs), 0o600)
	case strings.HasPrefix(cmd, "pg_restore"):
		f.restored = append(f.restored, spec.Cmd[len(spec.Cmd)-1])
		return runtime.RunResult{}, nil
	case strings.HasPrefix(cmd, "sh -c cp"): // redis restore copy
		f.restored = append(f.restored, envs)
		return runtime.RunResult{}, nil
	}
	return runtime.RunResult{ExitCode: 127, Output: "unexpected command: " + cmd}, nil
}

type fakeRemote struct {
	mu   sync.Mutex
	objs map[string][]byte
	fail bool
}

func (r *fakeRemote) Put(_ context.Context, key, file string) error {
	b, err := os.ReadFile(file)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail {
		return errors.New("bucket unreachable")
	}
	r.objs[key] = b
	return err
}

func (r *fakeRemote) Get(_ context.Context, key, dst string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.objs[key]
	if !ok {
		return errors.New("no such key")
	}
	return os.WriteFile(dst, b, 0o600)
}

func (r *fakeRemote) Delete(_ context.Context, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.objs, key)
	return nil
}

type harness struct {
	m      *Manager
	rt     *fakeRT
	remote *fakeRemote
	st     *store.Store
	ctx    context.Context
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(context.Background(), filepath.Join(dir, "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _ := secrets.New(make([]byte, secrets.KeySize))
	rt := newFakeRT()
	remote := &fakeRemote{objs: map[string][]byte{}}
	m := &Manager{
		Store: st, Box: box, RT: rt, Network: "parcel", BackupDir: filepath.Join(dir, "backups"),
		Remote: remote, RemotePrefix: "parcel", ProbeInterval: time.Millisecond, ReadyTimeout: 2 * time.Second,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	return &harness{m: m, rt: rt, remote: remote, st: st, ctx: context.Background()}
}

func (h *harness) create(t *testing.T, name, kind string) store.Service {
	t.Helper()
	sv, err := h.m.Create(h.ctx, CreateRequest{Name: name, Kind: kind})
	if err != nil {
		t.Fatal(err)
	}
	h.m.Wait()
	sv, _ = h.st.GetService(h.ctx, sv.ID)
	if sv.Status != store.ServiceRunning {
		t.Fatalf("%s not running: %+v", name, sv)
	}
	return sv
}

func TestCreateWaitsForReadinessAndLinks(t *testing.T) {
	h := newHarness(t)
	h.rt.notReadyN = 3
	sv := h.create(t, "main", store.KindPostgres)

	spec := h.rt.running["parcel-svc-main"]
	if spec.Image != "postgres:17-alpine" || spec.Volumes[0] != "parcel-svc-main-data:/var/lib/postgresql/data" ||
		spec.Labels[runtime.LabelService] != sv.ID {
		t.Fatalf("spec = %+v", spec)
	}
	secret, _ := h.st.GetServiceSecret(h.ctx, h.m.Box, sv.ID)
	if len(secret.Password) < 24 || !strings.Contains(strings.Join(spec.Env, " "), "POSTGRES_PASSWORD="+secret.Password) {
		t.Fatalf("password not passed: %v", spec.Env)
	}

	p, _ := h.st.CreateProject(h.ctx, store.Project{Name: "web"})
	cache := h.create(t, "cache", store.KindRedis)
	h.st.LinkService(h.ctx, sv.ID, p.ID, "", store.LinkProduction)
	h.st.LinkService(h.ctx, cache.ID, p.ID, "SESSION_", store.LinkAll)

	prod, _ := h.m.LinkedEnv(h.ctx, p.ID, store.EnvProduction)
	preview, _ := h.m.LinkedEnv(h.ctx, p.ID, store.EnvPreview)
	joined := strings.Join(prod, "\n")
	if len(prod) != 2 || !strings.Contains(joined, "DATABASE_URL=postgres://app:"+secret.Password+"@parcel-svc-main:5432/app?sslmode=disable") ||
		!strings.Contains(joined, "SESSION_REDIS_URL=redis://:") {
		t.Fatalf("production env = %v", prod)
	}
	if len(preview) != 1 || !strings.HasPrefix(preview[0], "SESSION_REDIS_URL=") {
		t.Fatalf("preview env = %v (database is production-only)", preview)
	}

	if err := h.m.Delete(h.ctx, "main", false); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("delete while linked: %v", err)
	}
}

func TestNeverReadyFails(t *testing.T) {
	h := newHarness(t)
	h.rt.notReadyN = 1 << 30
	h.m.ReadyTimeout = 50 * time.Millisecond
	sv, _ := h.m.Create(h.ctx, CreateRequest{Name: "slow", Kind: store.KindPostgres})
	h.m.Wait()
	sv, _ = h.st.GetService(h.ctx, sv.ID)
	if sv.Status != store.ServiceFailed || !strings.Contains(sv.Error, "connection refused") {
		t.Fatalf("sv = %+v", sv)
	}
}

func TestBackupRetentionRestoreAndDelete(t *testing.T) {
	h := newHarness(t)
	sv := h.create(t, "main", store.KindPostgres)
	sv.BackupKeep = 2
	h.st.UpdateServiceSettings(h.ctx, sv)

	var first store.Backup
	for i := 0; i < 3; i++ {
		b, err := h.m.Backup(h.ctx, "main", store.TriggerManual)
		if err != nil || b.Status != store.BackupDone || b.SizeBytes == 0 || len(b.SHA256) != 64 {
			t.Fatalf("backup %d = %+v %v", i, b, err)
		}
		if b.RemoteKey != "parcel/main/"+b.ID+".dump" || h.remote.objs[b.RemoteKey] == nil {
			t.Fatalf("not uploaded: %+v", b)
		}
		if st, _ := os.Stat(b.File); st.Mode().Perm() != 0o640 {
			t.Fatalf("mode = %v", st.Mode())
		}
		if i == 0 {
			first = b
		}
	}
	list, _ := h.st.ListBackups(h.ctx, sv.ID)
	if len(list) != 2 {
		t.Fatalf("kept %d backups, want 2", len(list))
	}
	if _, err := os.Stat(first.File); !os.IsNotExist(err) {
		t.Fatal("pruned backup's file still on disk")
	}
	if _, ok := h.remote.objs[first.RemoteKey]; ok {
		t.Fatal("pruned backup still offsite")
	}

	// Restore from the offsite copy when the local file is gone.
	target := list[1]
	os.Remove(target.File)
	safety, err := h.m.Restore(h.ctx, sv.ID, target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if safety.Trigger != store.TriggerPreRestore || safety.Status != store.BackupDone {
		t.Fatalf("safety = %+v", safety)
	}
	if len(h.rt.restored) != 1 || !strings.Contains(h.rt.restored[0], target.ID) {
		t.Fatalf("restored = %v", h.rt.restored)
	}
	if _, err := h.st.GetBackup(h.ctx, target.ID); err != nil {
		t.Fatalf("the restored backup was pruned by the safety backup: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(target.File)); len(entries) != 2 { // newest kept + safety
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("download not cleaned up: %v", names)
	}

	// A corrupted local file is refused.
	list, _ = h.st.ListBackups(h.ctx, sv.ID)
	os.WriteFile(list[0].File, []byte("tampered"), 0o640)
	if _, err := h.m.Restore(h.ctx, sv.ID, list[0].ID); err == nil || !strings.Contains(err.Error(), "corrupted") {
		t.Fatalf("tampered restore: %v", err)
	}

	if err := h.m.Delete(h.ctx, "main", false); err != nil {
		t.Fatal(err)
	}
	if len(h.remote.objs) != 0 {
		t.Fatalf("offsite copies left: %v", h.remote.objs)
	}
	if _, err := os.Stat(filepath.Join(h.m.BackupDir, "main")); !os.IsNotExist(err) {
		t.Fatal("backup dir left behind")
	}
	if len(h.rt.removedVol) != 1 || h.rt.removedVol[0] != "parcel-svc-main-data" {
		t.Fatalf("volumes removed: %v", h.rt.removedVol)
	}
}

func TestFailedSafetyBackupBlocksRestore(t *testing.T) {
	h := newHarness(t)
	sv := h.create(t, "main", store.KindPostgres)
	b, _ := h.m.Backup(h.ctx, "main", store.TriggerManual)
	h.rt.failDumps = true
	if _, err := h.m.Restore(h.ctx, sv.ID, b.ID); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("err = %v", err)
	}
	if len(h.rt.restored) != 0 {
		t.Fatal("restored despite failed safety backup")
	}
}

func TestRedisRestoreReplacesDataAndRestarts(t *testing.T) {
	h := newHarness(t)
	sv := h.create(t, "cache", store.KindRedis)
	b, _ := h.m.Backup(h.ctx, "cache", store.TriggerManual)
	if !strings.HasSuffix(b.File, ".rdb") {
		t.Fatalf("file = %s", b.File)
	}
	if _, err := h.m.Restore(h.ctx, sv.ID, b.ID); err != nil {
		t.Fatal(err)
	}
	if len(h.rt.restored) != 1 || !strings.Contains(h.rt.restored[0], b.ID+".rdb") {
		t.Fatalf("restored = %v", h.rt.restored)
	}
	if got, _ := h.st.GetService(h.ctx, sv.ID); got.Status != store.ServiceRunning {
		t.Fatalf("not running after restore: %+v", got)
	}
}

func TestScheduler(t *testing.T) {
	h := newHarness(t)
	sv := h.create(t, "main", store.KindPostgres)
	created, _ := time.Parse(time.RFC3339Nano, sv.CreatedAt)

	h.m.RunDueBackups(h.ctx, created.Add(23*time.Hour))
	if list, _ := h.st.ListBackups(h.ctx, sv.ID); len(list) != 0 {
		t.Fatal("backed up before the interval")
	}
	h.m.RunDueBackups(h.ctx, created.Add(25*time.Hour))
	list, _ := h.st.ListBackups(h.ctx, sv.ID)
	if len(list) != 1 || list[0].Trigger != store.TriggerScheduled {
		t.Fatalf("list = %+v", list)
	}
	// The next one counts from that backup, not from creation.
	last, _ := time.Parse(time.RFC3339Nano, list[0].CreatedAt)
	h.m.RunDueBackups(h.ctx, last.Add(23*time.Hour))
	if list, _ := h.st.ListBackups(h.ctx, sv.ID); len(list) != 1 {
		t.Fatal("backed up again too soon")
	}

	sv.BackupIntervalHours = 0
	h.st.UpdateServiceSettings(h.ctx, sv)
	h.m.RunDueBackups(h.ctx, created.Add(100*time.Hour))
	if list, _ := h.st.ListBackups(h.ctx, sv.ID); len(list) != 1 {
		t.Fatal("disabled schedule still backed up")
	}
}

func TestReconcileRecreatesMissingContainer(t *testing.T) {
	h := newHarness(t)
	sv := h.create(t, "main", store.KindPostgres)
	h.rt.RemoveContainer(h.ctx, "parcel-svc-main") // e.g. someone ran docker rm
	if err := h.m.Reconcile(h.ctx); err != nil {
		t.Fatal(err)
	}
	h.m.Wait()
	if _, ok := h.rt.running["parcel-svc-main"]; !ok {
		t.Fatal("container not recreated")
	}
	if got, _ := h.st.GetService(h.ctx, sv.ID); got.Status != store.ServiceRunning {
		t.Fatalf("status = %s", got.Status)
	}
}

func TestEngines(t *testing.T) {
	if major("18-alpine") != 18 || major("8.4") != 8 || major("latest") != 0 {
		t.Fatal("major parsing")
	}
	if engines[store.KindPostgres].dataPath("18") != "/var/lib/postgresql" {
		t.Fatal("postgres 18 data path")
	}
	for kind, e := range engines {
		if e.dump == nil || e.probe.cmd == nil || e.url == nil || e.envVar == "" {
			t.Errorf("%s engine incomplete", kind)
		}
	}
}

type recordAlerts struct{ events []alerts.Event }

func (r *recordAlerts) Notify(_ context.Context, ev alerts.Event) bool {
	r.events = append(r.events, ev)
	return true
}

func TestScheduledBackupAlerts(t *testing.T) {
	h := newHarness(t)
	rec := &recordAlerts{}
	h.m.Alerts = rec
	sv := h.create(t, "main", store.KindPostgres)
	created, _ := time.Parse(time.RFC3339Nano, sv.CreatedAt)

	// Manual backups report to whoever ran them, not as alerts.
	h.rt.failDumps = true
	h.m.Backup(h.ctx, sv.ID, store.TriggerManual)
	if len(rec.events) != 0 {
		t.Fatalf("manual failure alerted: %+v", rec.events)
	}
	h.m.RunDueBackups(h.ctx, created.Add(25*time.Hour))
	if len(rec.events) != 1 || rec.events[0].Level != store.LevelCritical ||
		rec.events[0].Title != "Scheduled backup of main failed" || rec.events[0].Key != "backup:"+sv.ID {
		t.Fatalf("events = %+v", rec.events)
	}
	h.rt.failDumps = false
	h.remote.fail = true
	h.m.RunDueBackups(h.ctx, created.Add(50*time.Hour))
	if ev := rec.events[len(rec.events)-1]; ev.Level != store.LevelWarning || !strings.Contains(ev.Title, "offsite") {
		t.Fatalf("offsite event = %+v", ev)
	}
	h.remote.fail = false
	h.m.RunDueBackups(h.ctx, created.Add(75*time.Hour))
	if ev := rec.events[len(rec.events)-1]; ev.Level != store.LevelResolved {
		t.Fatalf("recovery event = %+v", ev)
	}
}
