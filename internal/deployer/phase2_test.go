package deployer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sandeep-selvaraj/parcel/internal/store"
)

func TestRollbackReusesImageWithoutRebuild(t *testing.T) {
	h := newHarness(t)
	p := h.project("web")
	a := h.deploy(p)
	b := h.deploy(p)
	builds := len(h.b.strips)

	if _, err := h.d.Rollback(h.ctx, b.ID); err == nil || !strings.Contains(err.Error(), "already live") {
		t.Fatalf("rollback to live deployment: %v", err)
	}
	dep, err := h.d.Rollback(h.ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	rb := h.wait(dep.ID)
	if rb.Status != store.StatusReady || rb.Image != a.Image || rb.RollbackOf != a.ID || rb.SourceKind != store.SourceRollback {
		t.Fatalf("rollback = %+v", rb)
	}
	if len(h.b.strips) != builds {
		t.Fatal("rollback rebuilt the image")
	}
	if r, _ := h.routeFor("web.apps.test"); r.Upstream != fmt.Sprintf("127.0.0.1:%d", rb.HostPort) {
		t.Fatalf("route = %+v, want rollback container", r)
	}
	if got, _ := h.st.GetDeployment(h.ctx, b.ID); got.Status != store.StatusSuperseded {
		t.Fatalf("rolled-back-from deployment = %s", got.Status)
	}

	failed := func() store.Deployment {
		h.b.err = errors.New("boom")
		defer func() { h.b.err = nil }()
		return h.deploy(p)
	}()
	if _, err := h.d.Rollback(h.ctx, failed.ID); err == nil {
		t.Fatal("rolled back to a failed deployment")
	}
}

func TestGarbageCollectionKeepsRecentBuilds(t *testing.T) {
	h := newHarness(t)
	h.d.opts.KeepArtifacts = 2
	p := h.project("web")
	var deps []store.Deployment
	for i := 0; i < 5; i++ {
		deps = append(deps, h.deploy(p))
	}
	// deps[4] is live; deps[3] and deps[2] are kept; deps[0..1] are removed.
	removed := h.rt.removedImages()
	want := []string{deps[0].Image, deps[1].Image}
	if !reflect.DeepEqual(removed, want) && !reflect.DeepEqual(removed, []string{want[1], want[0]}) {
		t.Fatalf("removed images = %v, want %v", removed, want)
	}
	for i, dep := range deps {
		got, _ := h.st.GetDeployment(h.ctx, dep.ID)
		if wantRemoved := i < 2; got.ArtifactRemoved != wantRemoved {
			t.Errorf("deps[%d] artifact_removed = %v, want %v", i, got.ArtifactRemoved, wantRemoved)
		}
	}
	if _, err := h.d.Rollback(h.ctx, deps[0].ID); err == nil || !strings.Contains(err.Error(), "cleaned up") {
		t.Fatalf("rollback to collected build: %v", err)
	}
	if _, err := h.d.Rollback(h.ctx, deps[2].ID); err != nil {
		t.Fatalf("rollback to kept build: %v", err)
	}
}

func TestGarbageCollectionSkipsImageServedByRollback(t *testing.T) {
	h := newHarness(t)
	h.d.opts.KeepArtifacts = 1
	p := h.project("web")
	a := h.deploy(p)
	h.deploy(p)
	// Roll back to a: the rollback is live on a's image. b is now the
	// newest superseded build (kept); a falls outside the keep window, but
	// its image is in use, so it must survive collection.
	rb, err := h.d.Rollback(h.ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.wait(rb.ID); got.Status != store.StatusReady || got.Image != a.Image {
		t.Fatalf("rollback = %+v", got)
	}
	for _, img := range h.rt.removedImages() {
		if img == a.Image {
			t.Fatalf("removed image %s while a rollback serves it", img)
		}
	}
	if got, _ := h.st.GetDeployment(h.ctx, a.ID); got.ArtifactRemoved {
		t.Fatal("a marked removed although its image is live")
	}
}

func TestPreviewDeploymentsAndTeardown(t *testing.T) {
	h := newHarness(t)
	p := h.project("web")
	h.st.SetEnvVar(h.ctx, h.d.box, p.ID, store.EnvPreview, "API_URL", "https://staging.example.com")
	prod := h.deploy(p)

	pv := h.deployWith(store.Deployment{ProjectID: p.ID, Environment: store.EnvPreview, PreviewKey: "pr-3", PRNumber: 3})
	if pv.Status != store.StatusReady || pv.URL != "http://web--pr-3.apps.test:8080" {
		t.Fatalf("preview = %s %s %s", pv.Status, pv.URL, pv.Error)
	}
	if got, _ := h.st.GetDeployment(h.ctx, prod.ID); got.Status != store.StatusReady {
		t.Fatal("preview deploy retired production")
	}
	if r, ok := h.routeFor("web--pr-3.apps.test"); !ok || r.Upstream != fmt.Sprintf("127.0.0.1:%d", pv.HostPort) {
		t.Fatalf("preview route = %+v %v", r, ok)
	}
	env := strings.Join(h.rt.specs[len(h.rt.specs)-1].Env, " ")
	if !strings.Contains(env, "API_URL=https://staging.example.com") || !strings.Contains(env, "PARCEL_ENV=preview") {
		t.Fatalf("preview env = %s", env)
	}

	// A second push to the same PR replaces the preview, not production.
	pv2 := h.deployWith(store.Deployment{ProjectID: p.ID, Environment: store.EnvPreview, PreviewKey: "pr-3", PRNumber: 3})
	if got, _ := h.st.GetDeployment(h.ctx, pv.ID); got.Status != store.StatusSuperseded {
		t.Fatalf("old preview = %s", got.Status)
	}

	// Closing the PR: live preview retired, queued one cancelled.
	queued, _ := h.st.CreateDeployment(h.ctx, store.Deployment{ProjectID: p.ID, Environment: store.EnvPreview, PreviewKey: "pr-3"})
	n, err := h.d.TeardownPreview(h.ctx, p.ID, "pr-3")
	if err != nil || n != 2 {
		t.Fatalf("teardown = %d, %v", n, err)
	}
	if _, ok := h.routeFor("web--pr-3.apps.test"); ok {
		t.Fatal("preview route still present")
	}
	if _, ok := h.routeFor("web.apps.test"); !ok {
		t.Fatal("production route removed by preview teardown")
	}
	if got, _ := h.st.GetDeployment(h.ctx, pv2.ID); got.Status != store.StatusSuperseded {
		t.Fatalf("torn-down preview = %s", got.Status)
	}
	h.d.Enqueue(queued.ID) // a worker picking it up must not resurrect the preview
	if got := h.wait(queued.ID); got.Status != store.StatusCancelled {
		t.Fatalf("queued preview = %s", got.Status)
	}
	if _, ok := h.routeFor("web--pr-3.apps.test"); ok {
		t.Fatal("cancelled preview went live")
	}
}

func TestStaticSiteServedWithoutContainer(t *testing.T) {
	h := newHarness(t)
	p, _ := h.st.CreateProject(h.ctx, store.Project{Name: "docs", BuildType: store.BuildStatic})
	dep := h.deploy(p)
	if dep.Status != store.StatusReady || dep.StaticRoot == "" || dep.HostPort != 0 {
		t.Fatalf("static deploy = %+v", dep)
	}
	if h.rt.count() != 0 {
		t.Fatal("static deploy started a container")
	}
	r, ok := h.routeFor("docs.apps.test")
	if !ok || r.Root != dep.StaticRoot || r.Upstream != "" || !r.SPA {
		t.Fatalf("route = %+v", r)
	}

	// 404.html present -> not an SPA.
	os.WriteFile(filepath.Join(dep.StaticRoot, "404.html"), []byte("nope"), 0o644)
	h.d.Sync(h.ctx)
	if r, _ := h.routeFor("docs.apps.test"); r.SPA {
		t.Fatal("site with 404.html treated as SPA")
	}

	second := h.deploy(p)
	rb, err := h.d.Rollback(h.ctx, dep.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := h.wait(rb.ID)
	if got.Status != store.StatusReady || got.StaticRoot == dep.StaticRoot {
		t.Fatalf("static rollback should copy files to its own dir: %+v", got)
	}
	if b, _ := os.ReadFile(filepath.Join(got.StaticRoot, "404.html")); string(b) != "nope" {
		t.Fatal("rollback copy missing files")
	}
	_ = second
}

func TestStaticGarbageCollectionRemovesFiles(t *testing.T) {
	h := newHarness(t)
	h.d.opts.KeepArtifacts = 1
	p, _ := h.st.CreateProject(h.ctx, store.Project{Name: "docs", BuildType: store.BuildStatic})
	first := h.deploy(p)
	h.deploy(p)
	h.deploy(p)
	if _, err := os.Stat(first.StaticRoot); !os.IsNotExist(err) {
		t.Fatalf("old static files not removed: %v", err)
	}
	if got, _ := h.st.GetDeployment(h.ctx, first.ID); !got.ArtifactRemoved {
		t.Fatal("artifact_removed not set")
	}
}

func TestCustomDomainsRouteToProduction(t *testing.T) {
	h := newHarness(t)
	p := h.project("web")
	prod := h.deploy(p)
	h.deployWith(store.Deployment{ProjectID: p.ID, Environment: store.EnvPreview, PreviewKey: "feat"})
	h.st.AddDomain(h.ctx, p.ID, "www.example.com")
	h.st.AddDomain(h.ctx, p.ID, "pending.example.com")
	h.st.RecordDomainCheck(h.ctx, "www.example.com", true, "")
	if err := h.d.Sync(h.ctx); err != nil {
		t.Fatal(err)
	}
	r, ok := h.routeFor("www.example.com")
	if !ok || r.Upstream != fmt.Sprintf("127.0.0.1:%d", prod.HostPort) {
		t.Fatalf("custom domain route = %+v %v", r, ok)
	}
	if _, ok := h.routeFor("pending.example.com"); ok {
		t.Fatal("unverified domain routed")
	}
}

func TestGitDeploymentFetchesAndNotifies(t *testing.T) {
	h := newHarness(t)
	n := &fakeNotifier{}
	h.d.Notifier = n
	p := h.project("web")

	dep := h.deployWith(store.Deployment{ProjectID: p.ID, SourceKind: store.SourceGit, Repo: "acme/web", GitSHA: "abcdef1234"})
	if dep.Status != store.StatusFailed || !strings.Contains(dep.Error, "GitHub integration") {
		t.Fatalf("git deploy without fetcher = %s: %s", dep.Status, dep.Error)
	}

	h.d.Fetcher = fakeFetcher{}
	n.waitFor(t, store.StatusBuilding, store.StatusFailed)
	n.reset()
	dep = h.deployWith(store.Deployment{ProjectID: p.ID, SourceKind: store.SourceGit, Repo: "acme/web", GitSHA: "abcdef1234"})
	if dep.Status != store.StatusReady {
		t.Fatalf("git deploy = %s: %s\n%s", dep.Status, dep.Error, h.logText(dep.ID))
	}
	if last := h.b.strips[len(h.b.strips)-1]; last != 1 {
		t.Fatalf("strip components = %d, want 1 for GitHub tarballs", last)
	}
	n.waitFor(t, store.StatusBuilding, store.StatusReady)

	h.d.Fetcher = fakeFetcher{err: errors.New("404 Not Found")}
	n.reset()
	dep = h.deployWith(store.Deployment{ProjectID: p.ID, SourceKind: store.SourceGit, Repo: "acme/web", GitSHA: "bad"})
	if dep.Status != store.StatusFailed || !strings.Contains(dep.Error, "fetch source") {
		t.Fatalf("fetch failure = %s: %s", dep.Status, dep.Error)
	}
	n.waitFor(t, store.StatusBuilding, store.StatusFailed)
}

func TestRedeployPicksUpLinkedEnvWithoutRebuild(t *testing.T) {
	h := newHarness(t)
	p := h.project("web")
	url := "postgres://first"
	h.d.LinkedEnv = func(_ context.Context, projectID, env string) ([]string, error) {
		return []string{"DATABASE_URL=" + url}, nil
	}
	if err := h.st.SetEnvVar(h.ctx, h.box, p.ID, store.EnvProduction, "DATABASE_URL", "postgres://override"); err != nil {
		t.Fatal(err)
	}
	a := h.deploy(p)
	envOf := func() string {
		h.rt.mu.Lock()
		defer h.rt.mu.Unlock()
		return strings.Join(h.rt.specs[len(h.rt.specs)-1].Env, "\n")
	}
	if e := envOf(); !strings.Contains(e, "DATABASE_URL=postgres://override") || strings.Count(e, "DATABASE_URL=") != 1 {
		t.Fatalf("project env var should win over the linked one:\n%s", e)
	}

	h.st.DeleteEnvVar(h.ctx, p.ID, store.EnvProduction, "DATABASE_URL")
	builds := len(h.b.strips)
	dep, err := h.d.Redeploy(h.ctx, p.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	rd := h.wait(dep.ID)
	if rd.Status != store.StatusReady || rd.Image != a.Image || len(h.b.strips) != builds {
		t.Fatalf("redeploy = %+v (rebuilt: %v)", rd, len(h.b.strips) != builds)
	}
	if e := envOf(); !strings.Contains(e, "DATABASE_URL=postgres://first") {
		t.Fatalf("linked env missing after redeploy:\n%s", e)
	}
	if _, err := h.d.Redeploy(h.ctx, p.ID, "nope"); err == nil {
		t.Fatal("redeployed a preview that doesn't exist")
	}
}
