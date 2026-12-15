package github

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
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

	"github.com/sandeep-selvaraj/parcel/internal/store"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type fakeDeployer struct {
	mu        sync.Mutex
	enqueued  []string
	teardowns []string
}

func (f *fakeDeployer) Enqueue(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.enqueued = append(f.enqueued, id)
	return nil
}

func (f *fakeDeployer) TeardownPreview(_ context.Context, projectID, key string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.teardowns = append(f.teardowns, key)
	return 1, nil
}

func sign(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func newHook(t *testing.T) (*WebhookHandler, *store.Store, *fakeDeployer, store.Project) {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	p, err := st.CreateProject(context.Background(), store.Project{Name: "web"})
	if err != nil {
		t.Fatal(err)
	}
	p.RepoURL, p.ProdBranch = "acme/site", "main"
	if err := st.UpdateProjectSettings(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	d := &fakeDeployer{}
	return &WebhookHandler{Secret: "s3cret", Store: st, Deployer: d, Log: quiet}, st, d, p
}

func deliver(t *testing.T, h http.Handler, event, delivery string, payload any, secret string) (int, webhookResult) {
	t.Helper()
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest("POST", "/webhooks/github", strings.NewReader(string(body)))
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-Hub-Signature-256", sign(secret, body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var res webhookResult
	json.Unmarshal(rec.Body.Bytes(), &res)
	return rec.Code, res
}

func TestWebhookRejectsBadSignature(t *testing.T) {
	h, _, _, _ := newHook(t)
	if code, _ := deliver(t, h, "ping", "1", map[string]any{}, "wrong"); code != 401 {
		t.Fatalf("code = %d", code)
	}
	if VerifySignature("", []byte("x"), sign("", []byte("x"))) {
		t.Fatal("empty secret must never verify")
	}
}

func push(ref, sha string) map[string]any {
	return map[string]any{
		"ref": ref, "after": sha,
		"repository":   map[string]any{"full_name": "Acme/Site"},
		"installation": map[string]any{"id": 42},
	}
}

func TestPushDeploysProductionBranchOnly(t *testing.T) {
	h, st, d, p := newHook(t)
	ctx := context.Background()

	code, res := deliver(t, h, "push", "a", push("refs/heads/main", "abc123"), "s3cret")
	if code != 202 || len(res.Deployments) != 1 {
		t.Fatalf("code %d res %+v", code, res)
	}
	dep, _ := st.GetDeployment(ctx, res.Deployments[0])
	if dep.Environment != store.EnvProduction || dep.SourceKind != store.SourceGit || dep.GitSHA != "abc123" || dep.Repo != "Acme/Site" {
		t.Fatalf("dep = %+v", dep)
	}
	if got, _ := st.GetProject(ctx, p.ID); got.GitHubInstallationID != 42 {
		t.Fatalf("installation not recorded: %+v", got)
	}

	// Redelivery is ignored; other branches, tags and deletes don't deploy.
	deliver(t, h, "push", "a", push("refs/heads/main", "abc123"), "s3cret")
	deliver(t, h, "push", "b", push("refs/heads/feature", "def"), "s3cret")
	deliver(t, h, "push", "c", push("refs/tags/v1", "def"), "s3cret")
	deliver(t, h, "push", "d", push("refs/heads/main", "0000000000000000000000000000000000000000"), "s3cret")
	if len(d.enqueued) != 1 {
		t.Fatalf("enqueued = %v", d.enqueued)
	}
}

func pr(action string, n int, headRepo string) map[string]any {
	return map[string]any{
		"action": action, "number": n,
		"pull_request": map[string]any{
			"head": map[string]any{"sha": "f00d", "ref": "feat", "repo": map[string]any{"full_name": headRepo}},
			"base": map[string]any{"repo": map[string]any{"full_name": "acme/site"}},
		},
		"repository":   map[string]any{"full_name": "acme/site"},
		"installation": map[string]any{"id": 42},
	}
}

func TestPullRequestPreviews(t *testing.T) {
	h, st, d, _ := newHook(t)
	_, res := deliver(t, h, "pull_request", "1", pr("opened", 7, "acme/site"), "s3cret")
	if len(res.Deployments) != 1 {
		t.Fatalf("res = %+v", res)
	}
	dep, _ := st.GetDeployment(context.Background(), res.Deployments[0])
	if dep.Environment != store.EnvPreview || dep.PreviewKey != "pr-7" || dep.PRNumber != 7 || dep.GitSHA != "f00d" {
		t.Fatalf("dep = %+v", dep)
	}

	_, res = deliver(t, h, "pull_request", "2", pr("opened", 8, "evil/site"), "s3cret")
	if len(res.Deployments) != 0 || !strings.Contains(res.Message, "fork") {
		t.Fatalf("fork PR deployed: %+v", res)
	}
	deliver(t, h, "pull_request", "3", pr("labeled", 7, "acme/site"), "s3cret")
	_, res = deliver(t, h, "pull_request", "4", pr("closed", 7, "acme/site"), "s3cret")
	if res.TornDown != 1 || len(d.teardowns) != 1 || d.teardowns[0] != "pr-7" || len(d.enqueued) != 1 {
		t.Fatalf("res %+v teardowns %v enqueued %v", res, d.teardowns, d.enqueued)
	}
}

// fakeGitHub records API calls.
type fakeGitHub struct {
	mu       sync.Mutex
	calls    []string
	comments map[int64]string
	tokens   int
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	body, _ := io.ReadAll(r.Body)
	switch {
	case r.URL.Path == "/app/installations/42/access_tokens":
		f.tokens++
		json.NewEncoder(w).Encode(map[string]any{"token": "inst-token", "expires_at": time.Now().Add(time.Hour)})
	case r.Header.Get("Authorization") != "Bearer inst-token":
		w.WriteHeader(401)
	case strings.HasSuffix(r.URL.Path, "/tarball/abc"):
		w.Write([]byte("tarball-bytes"))
	case strings.Contains(r.URL.Path, "/statuses/"):
		w.WriteHeader(201)
	case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/comments"):
		var out []map[string]any
		for id, b := range f.comments {
			out = append(out, map[string]any{"id": id, "body": b})
		}
		json.NewEncoder(w).Encode(out)
	case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/comments"):
		var c struct{ Body string }
		json.Unmarshal(body, &c)
		f.comments[int64(len(f.comments)+1)] = c.Body
		w.WriteHeader(201)
	case r.Method == "PATCH":
		var c struct{ Body string }
		json.Unmarshal(body, &c)
		f.comments[1] = c.Body
	default:
		w.WriteHeader(404)
	}
}

func TestClientAndIntegration(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	gh := &fakeGitHub{comments: map[int64]string{}}
	srv := httptest.NewServer(gh)
	defer srv.Close()
	c := NewClient(7, key, srv.URL)

	jwt, err := c.appJWT()
	if err != nil || strings.Count(jwt, ".") != 2 {
		t.Fatalf("jwt %q %v", jwt, err)
	}
	claims, _ := base64.RawURLEncoding.DecodeString(strings.Split(jwt, ".")[1])
	if !strings.Contains(string(claims), `"iss":"7"`) {
		t.Fatalf("claims = %s", claims)
	}

	dst := filepath.Join(t.TempDir(), "src.tar.gz")
	g := &Integration{Client: c, DashboardURL: "https://parcel.test", Log: quiet}
	p := store.Project{Name: "web", GitHubInstallationID: 42}
	dep := store.Deployment{ID: "dep_1", SourceKind: store.SourceGit, Repo: "acme/site", GitSHA: "abc", PRNumber: 3, Status: store.StatusBuilding}
	if err := g.Fetch(context.Background(), p, dep, dst); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "tarball-bytes" {
		t.Fatalf("tarball = %q", b)
	}

	g.DeploymentChanged(context.Background(), p, dep)
	dep.Status, dep.URL = store.StatusReady, "https://web--pr-3.apps.test"
	g.DeploymentChanged(context.Background(), p, dep)
	if len(gh.comments) != 1 || !strings.Contains(gh.comments[1], "web--pr-3.apps.test") ||
		!strings.HasPrefix(gh.comments[1], "<!-- parcel:web -->") {
		t.Fatalf("comments = %v", gh.comments)
	}
	if gh.tokens != 1 {
		t.Fatalf("installation token fetched %d times, want cached", gh.tokens)
	}
	if err := g.Fetch(context.Background(), store.Project{Name: "x"}, dep, dst); err == nil ||
		!strings.Contains(err.Error(), "isn't installed") {
		t.Fatalf("missing installation: %v", err)
	}
}
