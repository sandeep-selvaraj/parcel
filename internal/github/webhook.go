package github

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/sandeep-selvaraj/parcel/internal/store"
)

// Deployer is what webhooks drive (implemented by deployer.Deployer).
type Deployer interface {
	Enqueue(id string) error
	TeardownPreview(ctx context.Context, projectID, previewKey string) (int, error)
}

// WebhookHandler turns GitHub events into deployments.
type WebhookHandler struct {
	Secret   string
	Store    *store.Store
	Deployer Deployer
	Log      *slog.Logger

	mu   sync.Mutex
	seen []string // recent delivery IDs, to ignore redeliveries
}

// VerifySignature checks GitHub's X-Hub-Signature-256 header.
func VerifySignature(secret string, body []byte, header string) bool {
	sig, ok := strings.CutPrefix(header, "sha256=")
	if !ok || secret == "" {
		return false
	}
	want, err := hex.DecodeString(sig)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), want)
}

type webhookResult struct {
	Event       string   `json:"event"`
	Deployments []string `json:"deployments,omitempty"`
	TornDown    int      `json:"torn_down,omitempty"`
	Message     string   `json:"message,omitempty"`
}

func (h *WebhookHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 25<<20))
	if err != nil {
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		return
	}
	if !VerifySignature(h.Secret, body, r.Header.Get("X-Hub-Signature-256")) {
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	event := r.Header.Get("X-GitHub-Event")
	if h.duplicate(r.Header.Get("X-GitHub-Delivery")) {
		writeResult(w, webhookResult{Event: event, Message: "duplicate delivery ignored"})
		return
	}

	ctx := r.Context()
	var res webhookResult
	switch event {
	case "ping":
		res = webhookResult{Message: "pong"}
	case "push":
		res, err = h.onPush(ctx, body)
	case "pull_request":
		res, err = h.onPullRequest(ctx, body)
	case "installation", "installation_repositories":
		res, err = h.onInstallation(ctx, body)
	default:
		res = webhookResult{Message: "event ignored"}
	}
	if err != nil {
		h.Log.Error("github webhook failed", "event", event, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	res.Event = event
	writeResult(w, res)
}

func writeResult(w http.ResponseWriter, res webhookResult) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(res)
}

func (h *WebhookHandler) duplicate(id string) bool {
	if id == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range h.seen {
		if s == id {
			return true
		}
	}
	h.seen = append(h.seen, id)
	if len(h.seen) > 500 {
		h.seen = h.seen[len(h.seen)-500:]
	}
	return false
}

type repoRef struct {
	FullName string `json:"full_name"`
}

type installationRef struct {
	ID int64 `json:"id"`
}

// projectsFor finds connected projects and records the installation ID
// GitHub reports for the repo, so later API calls can authenticate.
func (h *WebhookHandler) projectsFor(ctx context.Context, repo string, inst installationRef) ([]store.Project, error) {
	ps, err := h.Store.ProjectsForRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	for i := range ps {
		if inst.ID != 0 && ps[i].GitHubInstallationID != inst.ID {
			if err := h.Store.SetGitHubInstallation(ctx, ps[i].ID, inst.ID); err != nil {
				return nil, err
			}
			ps[i].GitHubInstallationID = inst.ID
		}
	}
	return ps, nil
}

func (h *WebhookHandler) queue(ctx context.Context, dep store.Deployment) (string, error) {
	dep, err := h.Store.CreateDeployment(ctx, dep)
	if err != nil {
		return "", err
	}
	if err := h.Deployer.Enqueue(dep.ID); err != nil {
		msg := err.Error()
		_ = h.Store.UpdateDeployment(ctx, dep.ID, store.DeploymentUpdate{Status: store.Ptr(store.StatusFailed), Error: &msg})
		return "", err
	}
	return dep.ID, nil
}

func (h *WebhookHandler) onPush(ctx context.Context, body []byte) (webhookResult, error) {
	var ev struct {
		Ref          string          `json:"ref"`
		After        string          `json:"after"`
		Deleted      bool            `json:"deleted"`
		Repository   repoRef         `json:"repository"`
		Installation installationRef `json:"installation"`
	}
	if err := json.Unmarshal(body, &ev); err != nil {
		return webhookResult{}, fmt.Errorf("decode push: %w", err)
	}
	branch, isBranch := strings.CutPrefix(ev.Ref, "refs/heads/")
	if !isBranch || ev.Deleted || strings.Trim(ev.After, "0") == "" {
		return webhookResult{Message: "not a branch update"}, nil
	}
	ps, err := h.projectsFor(ctx, ev.Repository.FullName, ev.Installation)
	if err != nil {
		return webhookResult{}, err
	}
	res := webhookResult{}
	for _, p := range ps {
		if p.ProdBranch != branch {
			continue // previews come from pull requests
		}
		id, err := h.queue(ctx, store.Deployment{
			ProjectID: p.ID, Environment: store.EnvProduction, SourceKind: store.SourceGit,
			Repo: ev.Repository.FullName, GitSHA: ev.After, GitRef: branch,
		})
		if err != nil {
			return webhookResult{}, err
		}
		h.Log.Info("github push: deploying", "project", p.Name, "sha", ev.After, "deployment", id)
		res.Deployments = append(res.Deployments, id)
	}
	if len(res.Deployments) == 0 {
		res.Message = "no project deploys branch " + branch + " of " + ev.Repository.FullName
	}
	return res, nil
}

// PreviewKey is the preview group for a pull request.
func PreviewKey(pr int) string { return "pr-" + strconv.Itoa(pr) }

func (h *WebhookHandler) onPullRequest(ctx context.Context, body []byte) (webhookResult, error) {
	var ev struct {
		Action      string `json:"action"`
		Number      int    `json:"number"`
		PullRequest struct {
			Head struct {
				SHA  string  `json:"sha"`
				Ref  string  `json:"ref"`
				Repo repoRef `json:"repo"`
			} `json:"head"`
			Base struct {
				Repo repoRef `json:"repo"`
			} `json:"base"`
		} `json:"pull_request"`
		Repository   repoRef         `json:"repository"`
		Installation installationRef `json:"installation"`
	}
	if err := json.Unmarshal(body, &ev); err != nil {
		return webhookResult{}, fmt.Errorf("decode pull_request: %w", err)
	}
	ps, err := h.projectsFor(ctx, ev.Repository.FullName, ev.Installation)
	if err != nil {
		return webhookResult{}, err
	}
	key := PreviewKey(ev.Number)
	res := webhookResult{}

	switch ev.Action {
	case "opened", "synchronize", "reopened", "ready_for_review":
		// Fork PRs would run outside code with this repo's preview
		// secrets, so they're never built automatically.
		if !strings.EqualFold(ev.PullRequest.Head.Repo.FullName, ev.PullRequest.Base.Repo.FullName) {
			res.Message = "pull requests from forks are not deployed"
			return res, nil
		}
		for _, p := range ps {
			id, err := h.queue(ctx, store.Deployment{
				ProjectID: p.ID, Environment: store.EnvPreview, PreviewKey: key, PRNumber: ev.Number,
				SourceKind: store.SourceGit, Repo: ev.Repository.FullName,
				GitSHA: ev.PullRequest.Head.SHA, GitRef: ev.PullRequest.Head.Ref,
			})
			if err != nil {
				return webhookResult{}, err
			}
			h.Log.Info("github PR: deploying preview", "project", p.Name, "pr", ev.Number, "deployment", id)
			res.Deployments = append(res.Deployments, id)
		}
	case "closed":
		for _, p := range ps {
			n, err := h.Deployer.TeardownPreview(ctx, p.ID, key)
			if err != nil {
				return webhookResult{}, err
			}
			res.TornDown += n
		}
	default:
		res.Message = "action " + ev.Action + " ignored"
	}
	return res, nil
}

func (h *WebhookHandler) onInstallation(ctx context.Context, body []byte) (webhookResult, error) {
	var ev struct {
		Action       string          `json:"action"`
		Installation installationRef `json:"installation"`
		Repositories []repoRef       `json:"repositories"`
		Added        []repoRef       `json:"repositories_added"`
	}
	if err := json.Unmarshal(body, &ev); err != nil {
		return webhookResult{}, fmt.Errorf("decode installation: %w", err)
	}
	if ev.Action == "deleted" || ev.Action == "removed" {
		return webhookResult{Message: "noted"}, nil
	}
	linked := 0
	for _, repo := range append(ev.Repositories, ev.Added...) {
		ps, err := h.projectsFor(ctx, repo.FullName, ev.Installation)
		if err != nil {
			return webhookResult{}, err
		}
		linked += len(ps)
	}
	return webhookResult{Message: fmt.Sprintf("linked %d project(s)", linked)}, nil
}
