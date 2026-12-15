package upkeep

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/runtime"
	"github.com/sandeep-selvaraj/parcel/internal/secrets"
	"github.com/sandeep-selvaraj/parcel/internal/store"
)

type fakeDocker struct {
	images  []runtime.Image
	removed []string
	inUse   map[string]bool
	volumes []string
	label   string
	cache   time.Duration
}

func (f *fakeDocker) ListImages(context.Context, string) ([]runtime.Image, error) {
	return f.images, nil
}
func (f *fakeDocker) RemoveImage(_ context.Context, ref string) error {
	if f.inUse[ref] {
		return errors.New("image is in use by a container")
	}
	f.removed = append(f.removed, ref)
	return nil
}
func (f *fakeDocker) PruneImages(_ context.Context, label string) (uint64, error) {
	f.label = label
	return 100, nil
}
func (f *fakeDocker) PruneBuildCache(_ context.Context, d time.Duration) (uint64, error) {
	f.cache = d
	return 1000, nil
}
func (f *fakeDocker) ListVolumes(context.Context, string) ([]string, error) { return f.volumes, nil }

func TestRun(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, _ := secrets.New(make([]byte, secrets.KeySize))
	now := time.Now()
	old := now.Add(-48 * time.Hour)

	p, _ := st.CreateProject(ctx, store.Project{Name: "web"})
	mk := func(status, image string, removed bool) store.Deployment {
		d, _ := st.CreateDeployment(ctx, store.Deployment{ProjectID: p.ID, Environment: store.EnvProduction, SourceKind: store.SourceUpload})
		u := store.DeploymentUpdate{Status: &status}
		if image != "" {
			u.Image = &image
		}
		if removed {
			u.ArtifactRemoved = true
		}
		if err := st.UpdateDeployment(ctx, d.ID, u); err != nil {
			t.Fatal(err)
		}
		return d
	}
	live := mk(store.StatusReady, "parcel/web:live", false)
	mk(store.StatusSuperseded, "parcel/web:rollback", false)
	mk(store.StatusSuperseded, "parcel/web:gced", true)
	building := mk(store.StatusBuilding, "", false)
	st.CreateService(ctx, box, store.Service{Name: "db", Kind: store.KindRedis, Version: "7"}, "pw")

	d := &fakeDocker{
		inUse: map[string]bool{"parcel/web:busy": true},
		images: []runtime.Image{
			{Tags: []string{"parcel/web:live"}, Size: 1, Created: old},
			{Tags: []string{"parcel/web:rollback"}, Size: 1, Created: old},
			{Tags: []string{"parcel/web:gced"}, Size: 10, Created: old},           // GC missed it
			{Tags: []string{"parcel/deleted:abc"}, Size: 20, Created: old},        // project deleted
			{Tags: []string{"parcel/web:fresh"}, Size: 1, Created: now},           // maybe mid-build
			{Tags: []string{"parcel/web:busy"}, Size: 1, Created: old},            // a container uses it
			{Tags: []string{"parcel/x:1", "nginx:latest"}, Size: 5, Created: old}, // shared with a non-Parcel tag
		},
		volumes: []string{"parcel-svc-db-data", "parcel-svc-gone-data"},
	}

	logs, sources := filepath.Join(dir, "logs"), filepath.Join(dir, "sources")
	os.MkdirAll(logs, 0o755)
	os.MkdirAll(sources, 0o755)
	write := func(path string, mod time.Time) {
		os.WriteFile(path, []byte("x"), 0o644)
		os.Chtimes(path, mod, mod)
	}
	write(filepath.Join(logs, live.ID+".log"), old)
	write(filepath.Join(logs, live.ID+".log.done"), old)
	write(filepath.Join(logs, "dep_deleted.log"), old)
	write(filepath.Join(logs, "dep_deleted.log.done"), old)
	write(filepath.Join(logs, "dep_new.log"), now)
	write(filepath.Join(sources, building.ID+".tar.gz"), old) // still building
	write(filepath.Join(sources, live.ID+".tar.gz"), old)     // left by a crash
	write(filepath.Join(sources, "dep_deleted.tar.gz"), old)

	// Old rows expire; recent ones stay.
	st.InsertMetrics(ctx, []store.MetricSample{
		{TS: now.Add(-8 * 24 * time.Hour).Unix(), Scope: "host"},
		{TS: now.Unix(), Scope: "host"},
	})
	st.AddAudit(ctx, store.AuditEntry{Actor: "a", Action: "x"})

	j := &Janitor{Store: st, Docker: d, LogDir: logs, SourceDir: sources,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	r := j.Run(ctx, now)

	sort.Strings(r.ImagesRemoved)
	want := []string{"parcel/deleted:abc", "parcel/web:gced", "parcel/x:1"}
	if len(r.ImagesRemoved) != len(want) {
		t.Fatalf("removed = %v, want %v", r.ImagesRemoved, want)
	}
	for i := range want {
		if r.ImagesRemoved[i] != want[i] {
			t.Fatalf("removed = %v, want %v", r.ImagesRemoved, want)
		}
	}
	// 10 + 20 from fully removed images (not the shared one), 100 + 1000 from prunes.
	if r.BytesReclaimed != 1130 {
		t.Errorf("reclaimed = %d", r.BytesReclaimed)
	}
	if d.label != runtime.LabelManaged || d.cache != DefaultBuildCache {
		t.Errorf("prune args: label %q cache %v", d.label, d.cache)
	}
	if len(r.OrphanVolumes) != 1 || r.OrphanVolumes[0] != "parcel-svc-gone-data" {
		t.Errorf("orphans = %v", r.OrphanVolumes)
	}
	if len(r.Errors) != 1 { // the busy image
		t.Errorf("errors = %v", r.Errors)
	}
	if r.FilesRemoved != 4 {
		t.Errorf("files removed = %d", r.FilesRemoved)
	}
	for _, keep := range []string{
		filepath.Join(logs, live.ID+".log"), filepath.Join(logs, "dep_new.log"),
		filepath.Join(sources, building.ID+".tar.gz"),
	} {
		if _, err := os.Stat(keep); err != nil {
			t.Errorf("%s was removed", keep)
		}
	}
	if r.MetricsRows != 1 || r.AuditRows != 0 {
		t.Errorf("rows: metrics %d audit %d", r.MetricsRows, r.AuditRows)
	}
	if j.Last() == nil || j.Running() {
		t.Error("report not kept")
	}
}
