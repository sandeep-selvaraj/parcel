// Package api serves parceld's HTTP API.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/logstream"
	"github.com/sandeep-selvaraj/parcel/internal/runtime"
	"github.com/sandeep-selvaraj/parcel/internal/store"
	"github.com/sandeep-selvaraj/parcel/internal/version"
)

// Pinger reports whether a dependency is healthy.
type Pinger interface {
	Ping(ctx context.Context) error
}

// Deployer runs deployments (implemented by deployer.Deployer).
type Deployer interface {
	Enqueue(id string) error
	Rollback(ctx context.Context, targetID string) (store.Deployment, error)
	Redeploy(ctx context.Context, projectID, previewKey string) (store.Deployment, error)
	TeardownPreview(ctx context.Context, projectID, previewKey string) (int, error)
	Sync(ctx context.Context) error
	// Host is the hostname a project (or one of its previews) is served at.
	Host(projectName, previewKey string) string
	URL(host string) string
	AppsDomain() string
	APIHost() string
}

// DomainChecker verifies custom domains (implemented by domains.Watcher).
type DomainChecker interface {
	CheckOne(ctx context.Context, d store.Domain) (bool, error)
}

// Deps are the API's dependencies.
type Deps struct {
	// Checks maps a dependency name (e.g. "database", "docker") to its
	// health check; /healthz fails if any of them fails.
	Checks   map[string]Pinger
	Store    *store.Store
	Box      store.Sealer
	Deployer Deployer
	Domains  DomainChecker
	// Services manages databases; nil disables the services endpoints.
	Services ServiceManager
	// Tunnel is set in Cloudflare Tunnel mode.
	Tunnel TunnelStatus
	// Ops serves metrics, alerts and server upkeep; nil disables them.
	Ops *Ops
	// PublicIPs are shown in DNS instructions for custom domains.
	PublicIPs []string
	// GitHubWebhook, if set, is served at POST /webhooks/github.
	GitHubWebhook http.Handler
	// UI, if set, serves the dashboard for paths outside /api.
	UI        http.Handler
	Logs      *logstream.Store
	Runtime   runtime.Runtime
	SourceDir string
	// MaxUploadBytes caps a source upload (compressed). Default 500 MiB.
	MaxUploadBytes int64
	Log            *slog.Logger
}

// Server serves the API.
type Server struct {
	Deps
	// patterns are the authenticated routes, for tests.
	patterns []string
}

// New returns a Server.
func New(d Deps) *Server {
	if d.MaxUploadBytes == 0 {
		d.MaxUploadBytes = 500 << 20
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	return &Server{Deps: d}
}

// Handler returns the root HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /api/v1/version", s.version)

	s.patterns = nil
	authed := func(pattern string, h http.HandlerFunc) {
		s.patterns = append(s.patterns, pattern)
		mux.Handle(pattern, s.requireAuth(s.audited(pattern, h)))
	}
	// Owner-only routes; members' attempts are still audited (as 403s).
	owner := func(pattern string, h http.HandlerFunc) {
		s.patterns = append(s.patterns, pattern)
		mux.Handle(pattern, s.requireAuth(s.audited(pattern, requireOwner(h))))
	}
	authed("GET /api/v1/whoami", s.whoami)
	authed("GET /api/v1/projects", s.listProjects)
	authed("POST /api/v1/projects", s.createProject)
	authed("GET /api/v1/projects/{project}", s.getProject)
	authed("PATCH /api/v1/projects/{project}", s.updateProject)
	authed("GET /api/v1/projects/{project}/deployments", s.listDeployments)
	authed("POST /api/v1/projects/{project}/deployments", s.createDeployment)
	authed("GET /api/v1/projects/{project}/logs", s.runtimeLogs)
	authed("GET /api/v1/projects/{project}/env", s.listEnv)
	authed("PUT /api/v1/projects/{project}/env/{key}", s.setEnv)
	authed("DELETE /api/v1/projects/{project}/env/{key}", s.deleteEnv)
	authed("GET /api/v1/deployments/{id}", s.getDeployment)
	authed("GET /api/v1/deployments/{id}/events", s.deploymentEvents)
	authed("POST /api/v1/deployments/{id}/rollback", s.rollback)
	authed("POST /api/v1/projects/{project}/redeploy", s.redeploy)
	authed("GET /api/v1/projects/{project}/services", s.projectServices)
	authed("GET /api/v1/services", s.listServices)
	authed("POST /api/v1/services", s.createService)
	authed("GET /api/v1/services/{service}", s.getService)
	authed("PATCH /api/v1/services/{service}", s.updateService)
	owner("DELETE /api/v1/services/{service}", s.deleteService)
	authed("POST /api/v1/services/{service}/retry", s.retryService)
	authed("GET /api/v1/services/{service}/credentials", s.serviceCredentials)
	authed("POST /api/v1/services/{service}/links", s.linkService)
	authed("DELETE /api/v1/services/{service}/links/{project}", s.unlinkService)
	authed("GET /api/v1/services/{service}/backups", s.listBackups)
	authed("POST /api/v1/services/{service}/backups", s.createBackup)
	authed("GET /api/v1/services/{service}/backups/{backup}/download", s.downloadBackup)
	authed("POST /api/v1/services/{service}/backups/{backup}/restore", s.restoreBackup)
	authed("DELETE /api/v1/services/{service}/backups/{backup}", s.deleteBackup)
	authed("GET /api/v1/projects/{project}/previews", s.listPreviews)
	authed("DELETE /api/v1/projects/{project}/previews/{key}", s.deletePreview)
	authed("GET /api/v1/projects/{project}/domains", s.listDomains)
	authed("POST /api/v1/projects/{project}/domains", s.addDomain)
	authed("POST /api/v1/projects/{project}/domains/{hostname}/verify", s.verifyDomain)
	authed("DELETE /api/v1/projects/{project}/domains/{hostname}", s.deleteDomain)

	owner("GET /api/v1/users", s.listUsers)
	owner("POST /api/v1/users", s.createUser)
	owner("PATCH /api/v1/users/{user}", s.updateUser)
	owner("DELETE /api/v1/users/{user}", s.deleteUser)
	authed("GET /api/v1/tokens", s.listTokens)
	authed("POST /api/v1/tokens", s.createToken)
	authed("DELETE /api/v1/tokens/{token}", s.deleteToken)
	owner("GET /api/v1/audit", s.listAudit)

	if s.Ops != nil {
		authed("GET /api/v1/metrics", s.metrics)
		authed("GET /api/v1/metrics/summary", s.metricsSummary)
		authed("GET /api/v1/alerts", s.listAlerts)
		owner("GET /api/v1/alerts/channels", s.listChannels)
		owner("POST /api/v1/alerts/channels", s.createChannel)
		owner("DELETE /api/v1/alerts/channels/{channel}", s.deleteChannel)
		owner("POST /api/v1/alerts/channels/{channel}/test", s.testChannel)
		authed("GET /api/v1/system", s.system)
		owner("POST /api/v1/system/prune", s.prune)
	}

	if s.GitHubWebhook != nil {
		mux.Handle("POST /webhooks/github", s.GitHubWebhook)
	}
	if s.UI != nil {
		mux.Handle("/", s.UI)
	}

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "no such endpoint")
	})
	return s.logRequests(mux)
}

type healthResponse struct {
	Status string            `json:"status"`
	Checks map[string]string `json:"checks"`
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	names := make([]string, 0, len(s.Checks))
	for name := range s.Checks {
		names = append(names, name)
	}
	sort.Strings(names)

	resp := healthResponse{Status: "ok", Checks: make(map[string]string, len(names))}
	code := http.StatusOK
	for _, name := range names {
		if err := s.Checks[name].Ping(ctx); err != nil {
			resp.Status = "degraded"
			resp.Checks[name] = err.Error()
			code = http.StatusServiceUnavailable
			continue
		}
		resp.Checks[name] = "ok"
	}
	writeJSON(w, code, resp)
}

func (s *Server) version(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"version": version.Version,
		"commit":  version.Commit,
	})
}

// ---- auth ----

type ctxKey int

const userKey ctxKey = 0

func (s *Server) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" {
			writeError(w, http.StatusUnauthorized, "missing API token: send Authorization: Bearer <token>")
			return
		}
		u, err := s.Store.UserForToken(r.Context(), strings.TrimSpace(token))
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusUnauthorized, "invalid API token")
			return
		}
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey, u)))
	})
}

func (s *Server) whoami(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, r.Context().Value(userKey).(store.User))
}

// ---- helpers ----

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

type errorResponse struct {
	Error string `json:"error"`
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, errorResponse{Error: msg})
}

func (s *Server) internalError(w http.ResponseWriter, r *http.Request, err error) {
	s.Log.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
	writeError(w, http.StatusInternalServerError, "internal error")
}

// storeError maps store errors to HTTP responses.
func (s *Server) storeError(w http.ResponseWriter, r *http.Request, err error, what string) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, what+" not found")
	case errors.Is(err, store.ErrConflict):
		writeError(w, http.StatusConflict, err.Error())
	default:
		s.internalError(w, r, err)
	}
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach the underlying writer (for
// flushing streamed responses).
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		s.Log.Debug("request",
			"method", r.Method, "path", r.URL.Path,
			"status", rec.status, "duration", time.Since(start))
	})
}
