package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/sandeep-selvaraj/parcel/internal/secrets"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "parcel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func testBox(t *testing.T) *secrets.Box {
	t.Helper()
	b, err := secrets.New(make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestProjectCRUD(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)

	p, err := s.CreateProject(ctx, Project{Name: "blog"})
	if err != nil {
		t.Fatal(err)
	}
	if p.ID == "" || p.BuildType != BuildAuto || p.Port != 3000 || p.ProdBranch != "main" {
		t.Fatalf("defaults not applied: %+v", p)
	}
	if _, err := s.CreateProject(ctx, Project{Name: "blog"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate name: err = %v, want ErrConflict", err)
	}
	for _, bad := range []string{"", "Blog", "-blog", "blog-", "my_blog", "a.b"} {
		if _, err := s.CreateProject(ctx, Project{Name: bad}); err == nil {
			t.Errorf("accepted invalid name %q", bad)
		}
	}
	byID, err := s.GetProject(ctx, p.ID)
	if err != nil || byID.Name != "blog" {
		t.Fatalf("GetProject by id: %+v, %v", byID, err)
	}
	if _, err := s.GetProject(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing project: err = %v", err)
	}

	mem := 256
	p.BuildType, p.Port, p.MemoryLimitMB = BuildDockerfile, 8080, &mem
	if err := s.UpdateProjectSettings(ctx, p); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetProject(ctx, "blog")
	if got.BuildType != BuildDockerfile || got.Port != 8080 || got.MemoryLimitMB == nil || *got.MemoryLimitMB != 256 {
		t.Fatalf("update not applied: %+v", got)
	}
}

func TestDeploymentLifecycle(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	p, _ := s.CreateProject(ctx, Project{Name: "api"})

	d, err := s.CreateDeployment(ctx, Deployment{ProjectID: p.ID})
	if err != nil {
		t.Fatal(err)
	}
	if d.Status != StatusQueued || d.Environment != EnvProduction {
		t.Fatalf("new deployment: %+v", d)
	}
	unfinished, _ := s.UnfinishedDeployments(ctx)
	if len(unfinished) != 1 {
		t.Fatalf("unfinished = %d, want 1", len(unfinished))
	}

	if err := s.UpdateDeployment(ctx, d.ID, DeploymentUpdate{Status: Ptr(StatusBuilding)}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateDeployment(ctx, d.ID, DeploymentUpdate{
		Status: Ptr(StatusReady), HostPort: Ptr(49000), ContainerID: Ptr("c1"), URL: Ptr("https://api.localhost"),
	}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetDeployment(ctx, d.ID)
	if got.Status != StatusReady || got.HostPort != 49000 || got.StartedAt == "" || got.FinishedAt == "" {
		t.Fatalf("after ready: %+v", got)
	}
	active, _ := s.ActiveDeployments(ctx)
	if len(active) != 1 || active[0].ID != d.ID {
		t.Fatalf("active = %+v", active)
	}
	if err := s.UpdateDeployment(ctx, "dpl_missing", DeploymentUpdate{Status: Ptr(StatusFailed)}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing: %v", err)
	}
}

func TestEnvVarsEncryptedAndScoped(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	box := testBox(t)
	p, _ := s.CreateProject(ctx, Project{Name: "web"})

	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.SetEnvVar(ctx, box, p.ID, EnvProduction, "API_KEY", "prod-secret"))
	must(s.SetEnvVar(ctx, box, p.ID, EnvPreview, "API_KEY", "preview-secret"))
	must(s.SetEnvVar(ctx, box, p.ID, EnvProduction, "API_KEY", "rotated")) // upsert

	var raw []byte
	must(s.DB.QueryRow(`SELECT value_enc FROM env_vars WHERE scope = 'production'`).Scan(&raw))
	if string(raw) == "rotated" {
		t.Fatal("value stored in plaintext")
	}

	prod, err := s.ListEnvVars(ctx, box, p.ID, EnvProduction)
	if err != nil || len(prod) != 1 || prod[0].Value != "rotated" {
		t.Fatalf("production vars = %+v, %v", prod, err)
	}
	prev, _ := s.ListEnvVars(ctx, box, p.ID, EnvPreview)
	if len(prev) != 1 || prev[0].Value != "preview-secret" {
		t.Fatalf("preview vars = %+v", prev)
	}

	if err := s.SetEnvVar(ctx, box, p.ID, EnvProduction, "1BAD", "x"); err == nil {
		t.Error("accepted invalid key")
	}
	if err := s.SetEnvVar(ctx, box, p.ID, "staging", "K", "x"); err == nil {
		t.Error("accepted invalid scope")
	}
	must(s.DeleteEnvVar(ctx, p.ID, EnvProduction, "API_KEY"))
	if err := s.DeleteEnvVar(ctx, p.ID, EnvProduction, "API_KEY"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

func TestAPITokens(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	u, err := s.EnsureUser(ctx, "Owner@Example.com", "owner")
	if err != nil {
		t.Fatal(err)
	}
	again, _ := s.EnsureUser(ctx, "owner@example.com", "member")
	if again.ID != u.ID || again.Role != "owner" {
		t.Fatalf("EnsureUser not idempotent: %+v vs %+v", again, u)
	}

	tok, err := s.CreateAPIToken(ctx, u.ID, "laptop")
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.UserForToken(ctx, tok)
	if err != nil || got.ID != u.ID {
		t.Fatalf("UserForToken = %+v, %v", got, err)
	}
	var stored string
	s.DB.QueryRow(`SELECT token_hash FROM api_tokens`).Scan(&stored)
	if stored == tok {
		t.Fatal("token stored in plaintext")
	}
	for _, bad := range []string{"", "pcl_wrong", tok[:len(tok)-1], "Bearer " + tok} {
		if _, err := s.UserForToken(ctx, bad); !errors.Is(err, ErrNotFound) {
			t.Errorf("UserForToken(%q) err = %v, want ErrNotFound", bad, err)
		}
	}
}

func TestProjectNamesRejectDoubleDash(t *testing.T) {
	if ValidProjectName("my--app") {
		t.Fatal(`"--" must be rejected: it separates project and preview key in hosts`)
	}
	if !ValidProjectName("my-app") {
		t.Fatal("single dash rejected")
	}
}

func TestPhase2ProjectAndDeploymentFields(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	p, err := s.CreateProject(ctx, Project{Name: "site", BuildType: BuildStatic, BuildCommand: "npm run docs", OutputDir: "site"})
	if err != nil {
		t.Fatal(err)
	}
	if p.BuildCommand != "npm run docs" || p.OutputDir != "site" {
		t.Fatalf("static settings not stored: %+v", p)
	}
	p.RepoURL, p.ProdBranch = "Acme/Site", "trunk"
	if err := s.UpdateProjectSettings(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGitHubInstallation(ctx, p.ID, 42); err != nil {
		t.Fatal(err)
	}
	byRepo, _ := s.ProjectsForRepo(ctx, "acme/site")
	if len(byRepo) != 1 || byRepo[0].GitHubInstallationID != 42 || byRepo[0].ProdBranch != "trunk" {
		t.Fatalf("ProjectsForRepo = %+v", byRepo)
	}

	if _, err := s.CreateDeployment(ctx, Deployment{ProjectID: p.ID, Environment: EnvPreview}); err == nil {
		t.Fatal("preview without key accepted")
	}
	if _, err := s.CreateDeployment(ctx, Deployment{ProjectID: p.ID, PreviewKey: "pr-1"}); err == nil {
		t.Fatal("production with preview key accepted")
	}
	pr, err := s.CreateDeployment(ctx, Deployment{ProjectID: p.ID, Environment: EnvPreview, PreviewKey: "pr-7",
		PRNumber: 7, SourceKind: SourceGit, Repo: "acme/site", GitSHA: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	if pr.SourceKind != SourceGit || pr.PRNumber != 7 || pr.PreviewKey != "pr-7" || pr.Repo != "acme/site" {
		t.Fatalf("preview deployment = %+v", pr)
	}
	s.UpdateDeployment(ctx, pr.ID, DeploymentUpdate{Status: Ptr(StatusReady), StaticRoot: Ptr("/srv/static/x")})
	active, _ := s.ActiveIn(ctx, p.ID, EnvPreview, "pr-7")
	if len(active) != 1 || !active[0].HasArtifact() {
		t.Fatalf("ActiveIn = %+v", active)
	}
	if other, _ := s.ActiveIn(ctx, p.ID, EnvProduction, ""); len(other) != 0 {
		t.Fatalf("production group should be empty: %+v", other)
	}

	s.UpdateDeployment(ctx, pr.ID, DeploymentUpdate{Status: Ptr(StatusSuperseded)})
	retired, _ := s.RetiredWithArtifacts(ctx, p.ID)
	if len(retired) != 1 {
		t.Fatalf("retired = %+v", retired)
	}
	s.UpdateDeployment(ctx, pr.ID, DeploymentUpdate{ArtifactRemoved: true})
	if retired, _ = s.RetiredWithArtifacts(ctx, p.ID); len(retired) != 0 {
		t.Fatalf("removed artifact still listed: %+v", retired)
	}
	got, _ := s.GetDeployment(ctx, pr.ID)
	if got.HasArtifact() {
		t.Fatal("HasArtifact true after removal")
	}
}

func TestDomains(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	p, _ := s.CreateProject(ctx, Project{Name: "web"})
	q, _ := s.CreateProject(ctx, Project{Name: "api"})

	for in, want := range map[string]string{"WWW.Example.com.": "www.example.com", " shop.example.co.uk ": "shop.example.co.uk"} {
		if got, err := NormalizeHostname(in); err != nil || got != want {
			t.Errorf("NormalizeHostname(%q) = %q, %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "localhost", "*.example.com", "1.2.3.4", "exa mple.com", "-a.com", "a.com:443"} {
		if _, err := NormalizeHostname(bad); err == nil {
			t.Errorf("NormalizeHostname(%q) accepted", bad)
		}
	}

	d, err := s.AddDomain(ctx, p.ID, "www.example.com")
	if err != nil || d.Verified {
		t.Fatalf("AddDomain = %+v, %v", d, err)
	}
	if _, err := s.AddDomain(ctx, q.ID, "www.example.com"); !errors.Is(err, ErrConflict) {
		t.Fatalf("domain claimed twice: %v", err)
	}
	s.RecordDomainCheck(ctx, "www.example.com", false, "no A record")
	d, _ = s.GetDomain(ctx, "www.example.com")
	if d.Verified || d.LastError != "no A record" || d.LastCheckedAt == "" {
		t.Fatalf("after failed check: %+v", d)
	}
	s.RecordDomainCheck(ctx, "www.example.com", true, "")
	s.RecordDomainCheck(ctx, "www.example.com", false, "dns timeout")
	d, _ = s.GetDomain(ctx, "www.example.com")
	if !d.Verified || d.VerifiedAt == "" {
		t.Fatalf("a failed re-check must not un-verify: %+v", d)
	}
	if ds, _ := s.ListDomains(ctx, q.ID); len(ds) != 0 {
		t.Fatalf("other project's domains = %+v", ds)
	}
	if err := s.DeleteDomain(ctx, q.ID, "www.example.com"); !errors.Is(err, ErrNotFound) {
		t.Fatal("deleted another project's domain")
	}
	if err := s.DeleteDomain(ctx, p.ID, "www.example.com"); err != nil {
		t.Fatal(err)
	}
}
