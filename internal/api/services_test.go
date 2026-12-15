package api

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeep-selvaraj/parcel/internal/services"
	"github.com/sandeep-selvaraj/parcel/internal/store"
)

// fakeServices is a store-backed stand-in for services.Manager.
type fakeServices struct {
	st       *store.Store
	box      store.Sealer
	dir      string
	restored []string
}

func (f *fakeServices) Create(ctx context.Context, req services.CreateRequest) (store.Service, error) {
	if req.Version == "" {
		req.Version = "latest"
	}
	sv, err := f.st.CreateService(ctx, f.box, store.Service{Name: req.Name, Kind: req.Kind, Version: req.Version}, "pw-"+req.Name)
	if err != nil {
		return sv, err
	}
	f.st.SetServiceState(ctx, sv.ID, store.ServiceRunning, "cid", "")
	return f.st.GetService(ctx, sv.ID)
}

func (f *fakeServices) Retry(ctx context.Context, id string) (store.Service, error) {
	return f.st.GetService(ctx, id)
}

func (f *fakeServices) Delete(ctx context.Context, id string, force bool) error {
	links, _ := f.st.ListLinks(ctx, id, "")
	if len(links) > 0 && !force {
		return store.ErrConflict
	}
	return f.st.DeleteService(ctx, id)
}

func (f *fakeServices) StartBackup(ctx context.Context, id string) (store.Backup, error) {
	b, err := f.st.CreateBackup(ctx, id, store.TriggerManual)
	if err != nil {
		return b, err
	}
	os.MkdirAll(f.dir, 0o750)
	b.Status, b.File, b.SizeBytes = store.BackupDone, filepath.Join(f.dir, b.ID+".sql.gz"), 4
	os.WriteFile(b.File, []byte("dump"), 0o600)
	f.st.FinishBackup(ctx, b)
	return b, nil
}

func (f *fakeServices) Restore(ctx context.Context, svcID, backupID string) (store.Backup, error) {
	if _, err := f.st.GetBackup(ctx, backupID); err != nil {
		return store.Backup{}, err
	}
	f.restored = append(f.restored, backupID)
	return store.Backup{ID: "bak_safety", Trigger: store.TriggerPreRestore, Status: store.BackupDone}, nil
}

func (f *fakeServices) DeleteBackup(ctx context.Context, svcID, backupID string) error {
	return f.st.DeleteBackup(ctx, backupID)
}

func (f *fakeServices) BackupFile(ctx context.Context, svcID, backupID string) (*os.File, store.Backup, func(), error) {
	b, err := f.st.GetBackup(ctx, backupID)
	if err != nil {
		return nil, b, nil, err
	}
	fh, err := os.Open(b.File)
	return fh, b, func() {}, err
}

func TestServicesEndpoints(t *testing.T) {
	e := newEnv(t)
	e.json("POST", "/api/v1/projects", map[string]any{"name": "web"}, 201, nil)

	var sv ServiceResponse
	e.json("POST", "/api/v1/services", map[string]any{"name": "main", "kind": "postgres"}, 202, &sv)
	if sv.Host != "parcel-svc-main" || sv.Port != 5432 || sv.EnvVar != "DATABASE_URL" {
		t.Fatalf("service = %+v", sv)
	}
	e.json("POST", "/api/v1/services", map[string]any{"name": "main", "kind": "redis"}, 409, nil)
	e.json("POST", "/api/v1/services", map[string]any{"name": "x", "kind": "mongodb"}, 400, nil)
	e.json("POST", "/api/v1/services", map[string]any{"name": "other", "kind": "postgres"}, 202, nil)
	e.json("POST", "/api/v1/services", map[string]any{"name": "cache", "kind": "redis"}, 202, nil)

	var creds services.Credentials
	e.json("GET", "/api/v1/services/main/credentials", nil, 200, &creds)
	if creds.Password != "pw-main" || !strings.HasPrefix(creds.URL, "postgres://app:pw-main@parcel-svc-main:5432/app") {
		t.Fatalf("creds = %+v", creds)
	}
	var list []ServiceResponse
	e.json("GET", "/api/v1/services", nil, 200, &list)
	if len(list) != 3 {
		t.Fatalf("list = %+v", list)
	}

	// Links, including a clash on the same variable name.
	e.json("POST", "/api/v1/services/main/links", map[string]any{"project": "web"}, 200, &sv)
	if len(sv.Links) != 1 || sv.Links[0].ProjectName != "web" || sv.Links[0].Scope != "all" {
		t.Fatalf("links = %+v", sv.Links)
	}
	e.json("POST", "/api/v1/services/other/links", map[string]any{"project": "web"}, 409, nil)
	e.json("POST", "/api/v1/services/other/links", map[string]any{"project": "web", "env_prefix": "OTHER_"}, 200, nil)
	e.json("POST", "/api/v1/services/cache/links", map[string]any{"project": "web", "scope": "everywhere"}, 400, nil)
	e.json("POST", "/api/v1/services/cache/links", map[string]any{"project": "nope"}, 404, nil)
	var links []store.Link
	e.json("GET", "/api/v1/projects/web/services", nil, 200, &links)
	if len(links) != 2 {
		t.Fatalf("project links = %+v", links)
	}
	e.json("DELETE", "/api/v1/services/main", nil, 409, nil)
	e.json("DELETE", "/api/v1/services/other/links/web", nil, 204, nil)
	e.json("DELETE", "/api/v1/services/other/links/web", nil, 404, nil)

	// Settings.
	e.json("PATCH", "/api/v1/services/main", map[string]any{"backup_interval_hours": 6, "backup_keep": 3}, 200, &sv)
	if sv.BackupIntervalHours != 6 || sv.BackupKeep != 3 {
		t.Fatalf("settings = %+v", sv)
	}
	e.json("PATCH", "/api/v1/services/main", map[string]any{"backup_keep": 0}, 400, nil)

	// Backups.
	var b store.Backup
	e.json("POST", "/api/v1/services/main/backups", nil, 202, &b)
	var bs []store.Backup
	e.json("GET", "/api/v1/services/main/backups", nil, 200, &bs)
	if len(bs) != 1 || !bs[0].Local {
		t.Fatalf("backups = %+v", bs)
	}
	resp := e.do("GET", "/api/v1/services/main/backups/"+b.ID+"/download", "", nil)
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(body) != "dump" ||
		!strings.HasPrefix(resp.Header.Get("Content-Disposition"), `attachment; filename="main-20`) ||
		!strings.HasSuffix(resp.Header.Get("Content-Disposition"), `.sql.gz"`) {
		t.Fatalf("download: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	var restored map[string]any
	e.json("POST", "/api/v1/services/main/backups/"+b.ID+"/restore", nil, 200, &restored)
	if restored["restored"] != b.ID {
		t.Fatalf("restore = %v", restored)
	}
	e.json("POST", "/api/v1/services/main/backups/bak_nope/restore", nil, 404, nil)
	e.json("DELETE", "/api/v1/services/main/backups/"+b.ID, nil, 204, nil)

	e.json("DELETE", "/api/v1/services/main?force=true", nil, 204, nil)
	e.json("GET", "/api/v1/services/main", nil, 404, nil)
}

func TestRedeployEndpoint(t *testing.T) {
	e := newEnv(t)
	e.json("POST", "/api/v1/projects", map[string]any{"name": "web"}, 201, nil)
	var d store.Deployment
	e.json("POST", "/api/v1/projects/web/redeploy", nil, 202, &d)
	if d.ID != "dep_redeploy" {
		t.Fatalf("d = %+v", d)
	}
	e.json("POST", "/api/v1/projects/web/redeploy?preview=missing", nil, 409, nil)
}
