package deployer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/builder"
	"github.com/sandeep-selvaraj/parcel/internal/logstream"
	"github.com/sandeep-selvaraj/parcel/internal/router"
	"github.com/sandeep-selvaraj/parcel/internal/runtime"
	"github.com/sandeep-selvaraj/parcel/internal/secrets"
	"github.com/sandeep-selvaraj/parcel/internal/store"
)

// ---- fakes ----

// fakeRuntime runs each "container" as an HTTP server on its host port.
type fakeRuntime struct {
	mu         sync.Mutex
	handler    http.HandlerFunc // what new containers serve; nil = never listen
	crashLoop  bool             // new containers report restarts, like a crashing app
	exposed    []int
	containers map[string]*fakeContainer
	n          int
	specs      []runtime.ContainerSpec
	removed    []string // images removed
}

type fakeContainer struct {
	spec     runtime.ContainerSpec
	srv      *http.Server
	running  bool
	restarts int
}

func newFakeRuntime() *fakeRuntime {
	return &fakeRuntime{
		containers: map[string]*fakeContainer{},
		handler:    func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "hello") },
	}
}

func (f *fakeRuntime) Ping(context.Context) error                  { return nil }
func (f *fakeRuntime) PullImage(context.Context, string) error     { return nil }
func (f *fakeRuntime) EnsureNetwork(context.Context, string) error { return nil }
func (f *fakeRuntime) RemoveImage(_ context.Context, ref string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.containers {
		if c.spec.Image == ref {
			return fmt.Errorf("image %s is in use", ref)
		}
	}
	f.removed = append(f.removed, ref)
	return nil
}

func (f *fakeRuntime) removedImages() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.removed...)
}

func (f *fakeRuntime) ImageExposedPorts(context.Context, string) ([]int, error) {
	return f.exposed, nil
}

func (f *fakeRuntime) RunContainer(_ context.Context, spec runtime.ContainerSpec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	id := fmt.Sprintf("c%d", f.n)
	c := &fakeContainer{spec: spec, running: true}
	if f.crashLoop {
		c.restarts = 3
	}
	if f.handler != nil {
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", spec.HostPort))
		if err != nil {
			return "", err
		}
		c.srv = &http.Server{Handler: f.handler}
		go c.srv.Serve(l)
	}
	f.containers[id] = c
	f.specs = append(f.specs, spec)
	return id, nil
}

func (f *fakeRuntime) InspectContainer(_ context.Context, id string) (runtime.ContainerInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.containers[id]
	if !ok {
		return runtime.ContainerInfo{}, runtime.ErrNotFound
	}
	return runtime.ContainerInfo{ID: id, Running: c.running, RestartCount: c.restarts,
		State: map[bool]string{true: "running", false: "exited"}[c.running]}, nil
}

func (f *fakeRuntime) StopContainer(_ context.Context, id string, _ int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c, ok := f.containers[id]; ok {
		c.running = false
		if c.srv != nil {
			c.srv.Close()
		}
	}
	return nil
}

func (f *fakeRuntime) RemoveContainer(ctx context.Context, id string) error {
	f.StopContainer(ctx, id, 0)
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.containers, id)
	return nil
}

func (f *fakeRuntime) ListContainers(context.Context, map[string]string) ([]runtime.ContainerInfo, error) {
	return nil, nil
}

func (f *fakeRuntime) ContainerLogs(context.Context, string, bool, int) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("Error: Cannot find module 'express'\n")), nil
}

func (f *fakeRuntime) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.containers)
}

type fakeBuilder struct {
	mu       sync.Mutex
	strategy string
	err      error
	strips   []int
}

func (b *fakeBuilder) Build(_ context.Context, req builder.Request) (builder.Result, error) {
	if _, err := os.Stat(req.Source); err != nil {
		return builder.Result{}, fmt.Errorf("source missing: %w", err)
	}
	fmt.Fprintln(req.Log, "#1 building", req.Tag)
	b.mu.Lock()
	b.strips = append(b.strips, req.StripComponents)
	b.mu.Unlock()
	return builder.Result{Strategy: b.strategy}, b.err
}

func (b *fakeBuilder) BuildStatic(_ context.Context, req builder.StaticRequest) (builder.Result, error) {
	if b.err != nil {
		return builder.Result{}, b.err
	}
	os.MkdirAll(req.OutDir, 0o755)
	os.WriteFile(filepath.Join(req.OutDir, "index.html"), []byte("<h1>static</h1>"), 0o644)
	return builder.Result{Strategy: builder.StrategyStatic}, nil
}

type fakeFetcher struct{ err error }

func (f fakeFetcher) Fetch(_ context.Context, _ store.Project, dep store.Deployment, dst string) error {
	if f.err != nil {
		return f.err
	}
	return os.WriteFile(dst, []byte("tarball of "+dep.GitSHA), 0o600)
}

type fakeNotifier struct {
	mu     sync.Mutex
	events []string // "<deployment>:<status>"
}

func (n *fakeNotifier) DeploymentChanged(_ context.Context, _ store.Project, dep store.Deployment) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.events = append(n.events, dep.Status)
}

func (n *fakeNotifier) reset() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.events = nil
}

// waitFor polls until the notifications equal want (they're sent just
// after the status is stored, so they can trail it slightly).
func (n *fakeNotifier) waitFor(t *testing.T, want ...string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if reflect.DeepEqual(n.statuses(), want) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("notifications = %v, want %v", n.statuses(), want)
}

func (n *fakeNotifier) statuses() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.events...)
}

type fakeRouter struct {
	mu     sync.Mutex
	routes []router.Route
	err    error
}

func (r *fakeRouter) Apply(_ context.Context, routes []router.Route) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	r.routes = routes
	return nil
}

func (r *fakeRouter) current() []router.Route {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.routes
}

// ---- harness ----

type harness struct {
	box       *secrets.Box
	t         *testing.T
	ctx       context.Context
	d         *Deployer
	st        *store.Store
	rt        *fakeRuntime
	b         *fakeBuilder
	r         *fakeRouter
	logs      *logstream.Store
	srcDir    string
	staticDir string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	st, err := store.Open(ctx, filepath.Join(dir, "parcel.db"))
	if err != nil {
		t.Fatal(err)
	}
	box, _ := secrets.New(make([]byte, secrets.KeySize))
	logs, _ := logstream.New(filepath.Join(dir, "logs"))
	h := &harness{
		box: box,
		t:   t, ctx: ctx, st: st, rt: newFakeRuntime(),
		b: &fakeBuilder{strategy: builder.StrategyDockerfile}, r: &fakeRouter{},
		logs: logs, srcDir: filepath.Join(dir, "sources"), staticDir: filepath.Join(dir, "static"),
	}
	os.MkdirAll(h.srcDir, 0o750)
	h.d = New(Options{
		SourceDir: h.srcDir, BuildDir: filepath.Join(dir, "builds"), StaticDir: h.staticDir,
		AppsDomain: "apps.test", URLScheme: "http", URLPort: 8080,
		APIHost: "parcel.test", APIUpstream: "127.0.0.1:7070",
		HealthTimeout: 2 * time.Second, DrainDelay: -1,
	}, st, box, h.rt, h.b, h.r, logs, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := h.d.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		h.d.Wait()
		for id := range h.rt.containers {
			h.rt.RemoveContainer(context.Background(), id)
		}
		st.Close()
	})
	return h
}

func (h *harness) project(name string) store.Project {
	p, err := h.st.CreateProject(h.ctx, store.Project{Name: name})
	if err != nil {
		h.t.Fatal(err)
	}
	return p
}

// deploy queues a production deployment with a dummy source and waits for it.
func (h *harness) deploy(p store.Project) store.Deployment {
	h.t.Helper()
	return h.deployWith(store.Deployment{ProjectID: p.ID})
}

// deployWith queues dep (writing a dummy upload) and waits for it to finish.
func (h *harness) deployWith(dep store.Deployment) store.Deployment {
	h.t.Helper()
	dep, err := h.st.CreateDeployment(h.ctx, dep)
	if err != nil {
		h.t.Fatal(err)
	}
	if dep.SourceKind == store.SourceUpload {
		os.WriteFile(filepath.Join(h.srcDir, dep.ID+".tar.gz"), []byte("src"), 0o600)
	}
	if err := h.d.Enqueue(dep.ID); err != nil {
		h.t.Fatal(err)
	}
	return h.wait(dep.ID)
}

func (h *harness) wait(id string) store.Deployment {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		got, _ := h.st.GetDeployment(h.ctx, id)
		if store.Terminal(got.Status) {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatalf("deployment %s did not finish", id)
	return store.Deployment{}
}

// routeFor returns the current route for host, if any.
func (h *harness) routeFor(host string) (router.Route, bool) {
	for _, r := range h.r.current() {
		if r.Host == host {
			return r, true
		}
	}
	return router.Route{}, false
}

func (h *harness) logText(id string) string {
	b, _ := os.ReadFile(h.logs.Path(id))
	return string(b)
}

// ---- tests ----

func TestDeploySuccessRoutesTraffic(t *testing.T) {
	h := newHarness(t)
	p := h.project("web")
	h.st.SetEnvVar(h.ctx, h.d.box, p.ID, store.EnvProduction, "API_KEY", "s3cret")
	h.rt.exposed = []int{80}

	dep := h.deploy(p)
	if dep.Status != store.StatusReady {
		t.Fatalf("status = %s (%s)\nlog:\n%s", dep.Status, dep.Error, h.logText(dep.ID))
	}
	if dep.URL != "http://web.apps.test:8080" || dep.HostPort == 0 || dep.Image == "" {
		t.Fatalf("deployment = %+v", dep)
	}

	routes := h.r.current()
	if len(routes) != 2 || routes[0].Host != "parcel.test" || !routes[0].Stream ||
		routes[1].Host != "web.apps.test" || routes[1].Upstream != fmt.Sprintf("127.0.0.1:%d", dep.HostPort) {
		t.Fatalf("routes = %+v", routes)
	}

	spec := h.rt.specs[0]
	env := strings.Join(spec.Env, " ")
	for _, want := range []string{"PORT=80", "API_KEY=s3cret", "PARCEL_ENV=production", "PARCEL_DEPLOYMENT_ID=" + dep.ID} {
		if !strings.Contains(env, want) {
			t.Errorf("env missing %q: %v", want, spec.Env)
		}
	}
	if spec.ContainerPort != 80 || spec.Labels[runtime.LabelDeployment] != dep.ID {
		t.Errorf("spec = %+v", spec)
	}
	if _, err := os.Stat(filepath.Join(h.srcDir, dep.ID+".tar.gz")); !errors.Is(err, os.ErrNotExist) {
		t.Error("source tarball not cleaned up")
	}
	if log := h.logText(dep.ID); !strings.Contains(log, "#1 building") || !strings.Contains(log, "Live at http://web.apps.test:8080") {
		t.Errorf("log missing build output or URL:\n%s", log)
	}
}

func TestRedeployReplacesPreviousContainer(t *testing.T) {
	h := newHarness(t)
	p := h.project("web")
	first := h.deploy(p)
	second := h.deploy(p)
	if second.Status != store.StatusReady {
		t.Fatalf("second deploy: %s %s", second.Status, second.Error)
	}
	old, _ := h.st.GetDeployment(h.ctx, first.ID)
	if old.Status != store.StatusSuperseded {
		t.Fatalf("first deployment status = %s, want superseded", old.Status)
	}
	if got := h.r.current()[1].Upstream; got != fmt.Sprintf("127.0.0.1:%d", second.HostPort) {
		t.Fatalf("route upstream = %s, want new container", got)
	}
	deadline := time.Now().Add(2 * time.Second)
	for h.rt.count() != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := h.rt.count(); n != 1 {
		t.Fatalf("containers = %d, want old one removed", n)
	}
}

func TestUnhealthyDeployKeepsOldVersionLive(t *testing.T) {
	h := newHarness(t)
	p := h.project("web")
	good := h.deploy(p)

	h.rt.handler = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) }
	bad := h.deploy(p)
	if bad.Status != store.StatusFailed || !strings.Contains(bad.Error, "HTTP 500") {
		t.Fatalf("bad deploy = %s: %s", bad.Status, bad.Error)
	}
	if log := h.logText(bad.ID); !strings.Contains(log, "Cannot find module 'express'") {
		t.Errorf("container output not copied into the build log:\n%s", log)
	}
	still, _ := h.st.GetDeployment(h.ctx, good.ID)
	if still.Status != store.StatusReady {
		t.Fatalf("previous deployment status = %s, want ready", still.Status)
	}
	if got := h.r.current()[1].Upstream; got != fmt.Sprintf("127.0.0.1:%d", good.HostPort) {
		t.Fatalf("route moved to failed deploy: %s", got)
	}
	if n := h.rt.count(); n != 1 {
		t.Fatalf("containers = %d, want failed one removed", n)
	}
}

func TestCrashLoopFailsFast(t *testing.T) {
	h := newHarness(t)
	h.d.opts.HealthTimeout = 30 * time.Second
	h.rt.handler = nil // never answers
	h.rt.crashLoop = true
	start := time.Now()
	dep := h.deploy(h.project("web"))
	if dep.Status != store.StatusFailed || !strings.Contains(dep.Error, "keeps crashing") {
		t.Fatalf("dep = %s: %s", dep.Status, dep.Error)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("crash loop took %s to fail; should not wait for the health timeout", took)
	}
}

func TestBuildFailure(t *testing.T) {
	h := newHarness(t)
	h.b.err = errors.New("npm ERR! missing script: build")
	dep := h.deploy(h.project("web"))
	if dep.Status != store.StatusFailed || !strings.Contains(dep.Error, "missing script") {
		t.Fatalf("dep = %+v", dep)
	}
	if h.rt.count() != 0 {
		t.Fatal("container started despite failed build")
	}
}

func TestRouterFailureRollsBack(t *testing.T) {
	h := newHarness(t)
	p := h.project("web")
	h.r.err = errors.New("caddy admin API unreachable")
	dep := h.deploy(p)
	if dep.Status != store.StatusFailed || !strings.Contains(dep.Error, "update routes") {
		t.Fatalf("dep = %s: %s", dep.Status, dep.Error)
	}
	if h.rt.count() != 0 {
		t.Fatal("container left running after route failure")
	}
}

func TestRailpackUsesProjectPort(t *testing.T) {
	h := newHarness(t)
	h.b.strategy = builder.StrategyRailpack
	h.rt.exposed = []int{8080} // ignored for Railpack builds
	dep := h.deploy(h.project("api"))
	if dep.Status != store.StatusReady {
		t.Fatalf("dep = %s: %s", dep.Status, dep.Error)
	}
	if spec := h.rt.specs[0]; spec.ContainerPort != 3000 {
		t.Fatalf("container port = %d, want project default 3000", spec.ContainerPort)
	}
}

func TestStartFailsInterruptedDeployments(t *testing.T) {
	h := newHarness(t)
	p := h.project("web")
	dep, _ := h.st.CreateDeployment(h.ctx, store.Deployment{ProjectID: p.ID})
	h.st.UpdateDeployment(h.ctx, dep.ID, store.DeploymentUpdate{Status: store.Ptr(store.StatusBuilding)})

	if err := h.d.Start(h.ctx); err != nil { // simulates parceld restarting
		t.Fatal(err)
	}
	got, _ := h.st.GetDeployment(h.ctx, dep.ID)
	if got.Status != store.StatusFailed || !strings.Contains(got.Error, "restarted") {
		t.Fatalf("interrupted deployment = %s: %s", got.Status, got.Error)
	}
}

func (f *fakeRuntime) RunOnce(context.Context, runtime.ContainerSpec) (runtime.RunResult, error) {
	return runtime.RunResult{}, nil
}

func (f *fakeRuntime) RemoveVolume(context.Context, string) error { return nil }

func TestDedupeEnvLastWins(t *testing.T) {
	got := dedupeEnv([]string{"A=1", "B=2", "A=3", "C=x=y"})
	if strings.Join(got, ",") != "A=3,B=2,C=x=y" {
		t.Fatalf("got %v", got)
	}
}
