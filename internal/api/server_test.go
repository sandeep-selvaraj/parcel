package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sandeep-selvaraj/parcel/internal/alerts"
	"github.com/sandeep-selvaraj/parcel/internal/update"
	"github.com/sandeep-selvaraj/parcel/internal/upkeep"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/logstream"
	"github.com/sandeep-selvaraj/parcel/internal/runtime"
	"github.com/sandeep-selvaraj/parcel/internal/secrets"
	"github.com/sandeep-selvaraj/parcel/internal/store"
)

type fakePinger struct{ err error }

func (f fakePinger) Ping(context.Context) error { return f.err }

type fakeEnqueuer struct {
	mu        sync.Mutex
	ids       []string
	err       error
	rollbacks []string
	teardowns []string
	syncs     int
}

func (f *fakeEnqueuer) Enqueue(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.ids = append(f.ids, id)
	return nil
}

func (f *fakeEnqueuer) Rollback(_ context.Context, id string) (store.Deployment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rollbacks = append(f.rollbacks, id)
	return store.Deployment{ID: "dep_rollback", RollbackOf: id, Status: store.StatusQueued}, nil
}

func (f *fakeEnqueuer) Redeploy(_ context.Context, projectID, key string) (store.Deployment, error) {
	if key == "missing" {
		return store.Deployment{}, errors.New("nothing is live to redeploy")
	}
	return store.Deployment{ID: "dep_redeploy", ProjectID: projectID, Status: store.StatusQueued}, nil
}

func (f *fakeEnqueuer) TeardownPreview(_ context.Context, projectID, key string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.teardowns = append(f.teardowns, key)
	if key == "missing" {
		return 0, nil
	}
	return 1, nil
}

func (f *fakeEnqueuer) Sync(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.syncs++
	return nil
}

func (f *fakeEnqueuer) Host(name, key string) string {
	if key != "" {
		return name + "--" + key + ".apps.test"
	}
	return name + ".apps.test"
}
func (f *fakeEnqueuer) URL(host string) string { return "https://" + host }
func (f *fakeEnqueuer) AppsDomain() string     { return "apps.test" }
func (f *fakeEnqueuer) APIHost() string        { return "parcel.test" }

// fakeChecker verifies domains whose name starts with "ok.".
type fakeChecker struct{ st *store.Store }

func (c fakeChecker) CheckOne(ctx context.Context, d store.Domain) (bool, error) {
	ok := strings.HasPrefix(d.Hostname, "ok.")
	msg := ""
	if !ok {
		msg = "no DNS records"
	}
	return ok, c.st.RecordDomainCheck(ctx, d.Hostname, ok, msg)
}

// fakeRuntime implements only ContainerLogs; other methods panic.
type fakeRuntime struct {
	runtime.Runtime
}

func (fakeRuntime) ContainerLogs(_ context.Context, id string, follow bool, tail int) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(fmt.Sprintf("logs for %s follow=%v tail=%d\n", id, follow, tail))), nil
}

type env struct {
	t     *testing.T
	srv   *httptest.Server
	st    *store.Store
	enq   *fakeEnqueuer
	logs  *logstream.Store
	token string
	s     *Server
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(context.Background(), filepath.Join(dir, "parcel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _ := secrets.New(make([]byte, secrets.KeySize))
	logs, _ := logstream.New(filepath.Join(dir, "logs"))
	enq := &fakeEnqueuer{}
	s := New(Deps{
		Checks: map[string]Pinger{"database": st}, Store: st, Box: box, Deployer: enq,
		Logs: logs, Runtime: fakeRuntime{}, SourceDir: filepath.Join(dir, "sources"),
		Domains: fakeChecker{st}, PublicIPs: []string{"203.0.113.7"},
		Services: &fakeServices{st: st, box: box, dir: filepath.Join(dir, "backups")},
		Ops: &Ops{
			Alerts:         &alerts.Notifier{Store: st, Box: box, Log: slog.New(slog.NewTextHandler(io.Discard, nil))},
			Janitor:        &upkeep.Janitor{Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil))},
			Updates:        &update.Checker{Disabled: true, Current: "dev"},
			SampleInterval: time.Minute,
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)

	u, _ := st.EnsureUser(context.Background(), "owner@example.com", "owner")
	tok, _ := st.CreateAPIToken(context.Background(), u.ID, "test")
	return &env{t: t, srv: srv, st: st, enq: enq, logs: logs, token: tok, s: s}
}

func (e *env) do(method, path, contentType string, body io.Reader) *http.Response {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, body)
	req.Header.Set("Authorization", "Bearer "+e.token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func (e *env) json(method, path string, body any, wantCode int, out any) {
	e.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	resp := e.do(method, path, "application/json", r)
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != wantCode {
		e.t.Fatalf("%s %s: code = %d, want %d; body: %s", method, path, resp.StatusCode, wantCode, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			e.t.Fatalf("decode %s: %v", raw, err)
		}
	}
}

func gzipBytes(s string) []byte {
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	gz.Write([]byte(s))
	gz.Close()
	return b.Bytes()
}

// ---- tests ----

func TestHealthz(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	tests := []struct {
		name       string
		dbErr      error
		dockerErr  error
		wantCode   int
		wantStatus string
	}{
		{"healthy", nil, nil, http.StatusOK, "ok"},
		{"db down", errors.New("disk I/O error"), nil, http.StatusServiceUnavailable, "degraded"},
		{"docker down", nil, errors.New("docker unreachable"), http.StatusServiceUnavailable, "degraded"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := New(Deps{Checks: map[string]Pinger{
				"database": fakePinger{tt.dbErr},
				"docker":   fakePinger{tt.dockerErr},
			}, Log: log}).Handler()
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))

			if rec.Code != tt.wantCode {
				t.Fatalf("code = %d, want %d", rec.Code, tt.wantCode)
			}
			var body healthResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.Status != tt.wantStatus {
				t.Fatalf("status = %q, want %q", body.Status, tt.wantStatus)
			}
			if tt.dockerErr != nil && (body.Checks["docker"] != tt.dockerErr.Error() || body.Checks["database"] != "ok") {
				t.Fatalf("checks = %v", body.Checks)
			}
		})
	}
}

func TestAuth(t *testing.T) {
	e := newEnv(t)
	for _, header := range []string{"", "Bearer ", "Bearer pcl_nope", "Basic abc"} {
		req, _ := http.NewRequest("GET", e.srv.URL+"/api/v1/projects", nil)
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		resp, _ := http.DefaultClient.Do(req)
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("Authorization %q: code = %d, want 401", header, resp.StatusCode)
		}
	}
	var u store.User
	e.json("GET", "/api/v1/whoami", nil, 200, &u)
	if u.Email != "owner@example.com" {
		t.Fatalf("whoami = %+v", u)
	}
	// Unauthenticated endpoints stay open.
	resp, _ := http.Get(e.srv.URL + "/healthz")
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("healthz code = %d", resp.StatusCode)
	}
}

func TestProjects(t *testing.T) {
	e := newEnv(t)
	var p store.Project
	e.json("POST", "/api/v1/projects", map[string]any{"name": "blog", "port": 8080}, 201, &p)
	if p.Name != "blog" || p.Port != 8080 || p.BuildType != store.BuildAuto {
		t.Fatalf("created = %+v", p)
	}
	e.json("POST", "/api/v1/projects", map[string]any{"name": "blog"}, 409, nil)
	e.json("POST", "/api/v1/projects", map[string]any{"name": "Bad_Name"}, 400, nil)
	e.json("POST", "/api/v1/projects", map[string]any{"name": "x", "build_type": "image"}, 400, nil)
	e.json("POST", "/api/v1/projects", map[string]any{"name": "x", "root_dir": "../etc"}, 400, nil)
	e.json("POST", "/api/v1/projects", map[string]any{"name": "x", "unknown": 1}, 400, nil)

	e.json("PATCH", "/api/v1/projects/blog", map[string]any{"port": 3001, "memory_limit_mb": 256}, 200, &p)
	if p.Port != 3001 || *p.MemoryLimitMB != 256 {
		t.Fatalf("patched = %+v", p)
	}
	e.json("PATCH", "/api/v1/projects/blog", map[string]any{"port": 70000}, 400, nil)
	e.json("GET", "/api/v1/projects/missing", nil, 404, nil)

	var list []store.Project
	e.json("GET", "/api/v1/projects", nil, 200, &list)
	if len(list) != 1 {
		t.Fatalf("list = %+v", list)
	}
}

func TestCreateDeploymentUpload(t *testing.T) {
	e := newEnv(t)
	e.json("POST", "/api/v1/projects", map[string]any{"name": "web"}, 201, nil)

	if resp := e.do("POST", "/api/v1/projects/web/deployments", "application/json", strings.NewReader("{}")); resp.StatusCode != 415 {
		t.Fatalf("json body: code = %d, want 415", resp.StatusCode)
	}
	if resp := e.do("POST", "/api/v1/projects/web/deployments", "application/gzip", strings.NewReader("not gzip")); resp.StatusCode != 400 {
		t.Fatalf("non-gzip body: code = %d, want 400", resp.StatusCode)
	}

	src := gzipBytes("pretend tarball")
	resp := e.do("POST", "/api/v1/projects/web/deployments?git_sha=abc123", "application/gzip", bytes.NewReader(src))
	if resp.StatusCode != 202 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("upload: code = %d: %s", resp.StatusCode, b)
	}
	var dep store.Deployment
	json.NewDecoder(resp.Body).Decode(&dep)
	if dep.Status != store.StatusQueued || dep.GitSHA != "abc123" {
		t.Fatalf("dep = %+v", dep)
	}
	saved, err := os.ReadFile(filepath.Join(e.s.SourceDir, dep.ID+".tar.gz"))
	if err != nil || !bytes.Equal(saved, src) {
		t.Fatalf("saved source mismatch: %v", err)
	}
	if len(e.enq.ids) != 1 || e.enq.ids[0] != dep.ID {
		t.Fatalf("enqueued = %v", e.enq.ids)
	}
}

func TestCreateDeploymentRejectsOversizedUpload(t *testing.T) {
	e := newEnv(t)
	e.s.MaxUploadBytes = 64
	e.json("POST", "/api/v1/projects", map[string]any{"name": "web"}, 201, nil)
	big := gzipBytes(strings.Repeat("random-ish data ", 1000) + fmt.Sprint(time.Now().UnixNano()))
	resp := e.do("POST", "/api/v1/projects/web/deployments", "application/gzip", bytes.NewReader(big))
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("code = %d, want 413", resp.StatusCode)
	}
	var ds []store.Deployment
	e.json("GET", "/api/v1/projects/web/deployments", nil, 200, &ds)
	if len(ds) != 1 || ds[0].Status != store.StatusFailed {
		t.Fatalf("deployment after rejected upload = %+v", ds)
	}
	entries, _ := os.ReadDir(e.s.SourceDir)
	if len(entries) != 0 {
		t.Fatalf("partial upload left behind: %v", entries)
	}
}

func TestImageProjectDeploysWithoutBody(t *testing.T) {
	e := newEnv(t)
	e.json("POST", "/api/v1/projects", map[string]any{"name": "nginx", "build_type": "image", "image": "nginx:alpine"}, 201, nil)
	var dep store.Deployment
	e.json("POST", "/api/v1/projects/nginx/deployments", nil, 202, &dep)
	if len(e.enq.ids) != 1 {
		t.Fatal("not enqueued")
	}
}

func TestGitURLProjectClonesWithoutBody(t *testing.T) {
	e := newEnv(t)
	for _, bad := range []string{"git@github.com:o/r.git", "https://user:tok@github.com/o/r", "file:///etc"} {
		e.json("POST", "/api/v1/projects", map[string]any{"name": "bad", "git_url": bad}, 400, nil)
	}
	// Without a git URL, a deploy still needs an upload.
	e.json("POST", "/api/v1/projects", map[string]any{"name": "plain"}, 201, nil)
	e.json("POST", "/api/v1/projects/plain/deployments", nil, 415, nil)

	var p store.Project
	e.json("POST", "/api/v1/projects", map[string]any{
		"name": "site", "git_url": " https://github.com/acme/site.git ", "prod_branch": "trunk",
	}, 201, &p)
	if p.GitURL != "https://github.com/acme/site.git" || p.ProdBranch != "trunk" {
		t.Fatalf("project = %+v", p)
	}
	var dep store.Deployment
	e.json("POST", "/api/v1/projects/site/deployments", nil, 202, &dep)
	if dep.SourceKind != store.SourceClone || dep.GitRef != "trunk" || len(e.enq.ids) != 1 {
		t.Fatalf("deployment = %+v (enqueued %v)", dep, e.enq.ids)
	}
	e.json("POST", "/api/v1/projects/site/deployments?branch=feature/x", nil, 202, &dep)
	if dep.GitRef != "feature/x" {
		t.Fatalf("branch override: %+v", dep)
	}
	e.json("POST", "/api/v1/projects/site/deployments?branch=--upload-pack=x", nil, 400, nil)

	// Clearing the URL turns it back into an upload project.
	var cleared store.Project
	e.json("PATCH", "/api/v1/projects/site", map[string]any{"git_url": ""}, 200, nil)
	e.json("GET", "/api/v1/projects/site", nil, 200, &cleared)
	if cleared.GitURL != "" {
		t.Fatalf("git_url not cleared: %+v", cleared)
	}
}

func TestDeploymentEventsSSE(t *testing.T) {
	e := newEnv(t)
	var p store.Project
	e.json("POST", "/api/v1/projects", map[string]any{"name": "web"}, 201, &p)
	dep, _ := e.st.CreateDeployment(context.Background(), store.Deployment{ProjectID: p.ID})

	w, _ := e.logs.Create(dep.ID)
	w.Printf("Building")
	go func() {
		time.Sleep(50 * time.Millisecond)
		fmt.Fprint(w, "step 1\r\n#2 progress\r50%\n")
		// Like the deployer: status goes terminal before the last lines.
		e.st.UpdateDeployment(context.Background(), dep.ID, store.DeploymentUpdate{Status: store.Ptr(store.StatusReady)})
		time.Sleep(400 * time.Millisecond)
		w.Printf("Live at http://web.localhost")
		w.Close()
	}()

	resp := e.do("GET", "/api/v1/deployments/"+dep.ID+"/events", "", nil)
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type = %q", ct)
	}
	body, _ := io.ReadAll(resp.Body)
	want := "event: log\ndata: ==> Building\n\n" +
		"event: log\ndata: step 1\n\n" +
		"event: log\ndata: #2 progress50%\n\n" +
		"event: log\ndata: ==> Live at http://web.localhost\n\n" +
		"event: status\ndata: "
	if !strings.HasPrefix(string(body), want) {
		t.Fatalf("SSE body:\n%s\nwant prefix:\n%s", body, want)
	}
	if !strings.Contains(string(body), "data: ==> Live at http://web.localhost\n\nevent: status") {
		t.Fatalf("lines logged after the status change were dropped:\n%s", body)
	}
	if !strings.Contains(string(body), `"status":"ready"`) {
		t.Fatalf("final status event missing: %s", body)
	}
}

func TestEnvVars(t *testing.T) {
	e := newEnv(t)
	e.json("POST", "/api/v1/projects", map[string]any{"name": "web"}, 201, nil)
	e.json("PUT", "/api/v1/projects/web/env/DATABASE_URL", map[string]string{"value": "postgres://x"}, 200, nil)
	e.json("PUT", "/api/v1/projects/web/env/DEBUG?scope=preview", map[string]string{"value": "1"}, 200, nil)
	e.json("PUT", "/api/v1/projects/web/env/1BAD", map[string]string{"value": "x"}, 400, nil)
	e.json("PUT", "/api/v1/projects/web/env/OK?scope=staging", map[string]string{"value": "x"}, 400, nil)
	e.json("PUT", "/api/v1/projects/web/env/OK", map[string]string{}, 400, nil)

	var vars []store.EnvVar
	e.json("GET", "/api/v1/projects/web/env", nil, 200, &vars)
	if len(vars) != 1 || vars[0].Key != "DATABASE_URL" || vars[0].Value != "postgres://x" {
		t.Fatalf("production vars = %+v", vars)
	}
	e.json("GET", "/api/v1/projects/web/env?scope=preview", nil, 200, &vars)
	if len(vars) != 1 || vars[0].Key != "DEBUG" {
		t.Fatalf("preview vars = %+v", vars)
	}
	e.json("DELETE", "/api/v1/projects/web/env/DATABASE_URL", nil, 204, nil)
	e.json("DELETE", "/api/v1/projects/web/env/DATABASE_URL", nil, 404, nil)
}

func TestRuntimeLogs(t *testing.T) {
	e := newEnv(t)
	var p store.Project
	e.json("POST", "/api/v1/projects", map[string]any{"name": "web"}, 201, &p)
	e.json("GET", "/api/v1/projects/web/logs", nil, 404, nil)

	dep, _ := e.st.CreateDeployment(context.Background(), store.Deployment{ProjectID: p.ID})
	e.st.UpdateDeployment(context.Background(), dep.ID, store.DeploymentUpdate{
		Status: store.Ptr(store.StatusReady), ContainerID: store.Ptr("c9"), HostPort: store.Ptr(4000),
	})
	resp := e.do("GET", "/api/v1/projects/web/logs?follow=1&tail=5", "", nil)
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "logs for c9 follow=true tail=5\n" {
		t.Fatalf("logs = %q", body)
	}
}

func TestDeploymentEventsEndsWithoutLog(t *testing.T) {
	e := newEnv(t)
	var p store.Project
	e.json("POST", "/api/v1/projects", map[string]any{"name": "web"}, 201, &p)
	dep, _ := e.st.CreateDeployment(context.Background(), store.Deployment{ProjectID: p.ID})
	e.st.UpdateDeployment(context.Background(), dep.ID, store.DeploymentUpdate{
		Status: store.Ptr(store.StatusFailed), Error: store.Ptr("upload interrupted"),
	})
	done := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(e.do("GET", "/api/v1/deployments/"+dep.ID+"/events", "", nil).Body)
		done <- string(b)
	}()
	select {
	case body := <-done:
		if !strings.Contains(body, `"status":"failed"`) {
			t.Fatalf("body = %s", body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stream hung for a deployment that never produced a log")
	}
}

func TestUnknownAPIPathIsJSON404(t *testing.T) {
	e := newEnv(t)
	e.json("GET", "/api/v1/nope", nil, 404, nil)
}
