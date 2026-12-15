package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/sandeep-selvaraj/parcel/internal/gitclone"
	"github.com/sandeep-selvaraj/parcel/internal/store"
)

// ---- projects ----

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) {
	ps, err := s.Store.ListProjects(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if ps == nil {
		ps = []store.Project{}
	}
	writeJSON(w, http.StatusOK, ps)
}

type projectRequest struct {
	Name          *string  `json:"name"`
	BuildType     *string  `json:"build_type"`
	Image         *string  `json:"image"`
	Port          *int     `json:"port"`
	RootDir       *string  `json:"root_dir"`
	CPULimit      *float64 `json:"cpu_limit"`
	MemoryLimitMB *int     `json:"memory_limit_mb"`
	BuildCommand  *string  `json:"build_command"`
	OutputDir     *string  `json:"output_dir"`
	// Repo connects a GitHub repository, "owner/name" ("" disconnects).
	Repo       *string `json:"repo"`
	ProdBranch *string `json:"prod_branch"`
	// GitURL deploys from a public git repository by URL ("" clears it).
	GitURL *string `json:"git_url"`
}

var repoRE = regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$`)
var branchRE = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`)

func relPath(p string) bool {
	return !filepath.IsAbs(p) && !strings.HasPrefix(filepath.Clean(p), "..")
}

func validBuildType(t string) bool {
	switch t {
	case store.BuildAuto, store.BuildDockerfile, store.BuildImage, store.BuildStatic:
		return true
	}
	return false
}

// apply copies set fields onto p and validates the result.
func (req projectRequest) apply(p *store.Project) error {
	if req.BuildType != nil {
		p.BuildType = *req.BuildType
	}
	if req.Image != nil {
		p.Image = *req.Image
	}
	if req.Port != nil {
		p.Port = *req.Port
	}
	if req.RootDir != nil {
		p.RootDir = *req.RootDir
	}
	if req.CPULimit != nil {
		p.CPULimit = req.CPULimit
	}
	if req.MemoryLimitMB != nil {
		p.MemoryLimitMB = req.MemoryLimitMB
	}
	if req.BuildCommand != nil {
		p.BuildCommand = strings.TrimSpace(*req.BuildCommand)
	}
	if req.OutputDir != nil {
		p.OutputDir = strings.TrimSpace(*req.OutputDir)
	}
	if req.Repo != nil {
		repo := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(*req.Repo), "https://github.com/"), ".git")
		if repo != "" && !repoRE.MatchString(repo) {
			return fmt.Errorf("repo must be owner/name")
		}
		if repo != p.RepoURL {
			p.GitHubInstallationID = 0 // learned again from the next webhook
		}
		p.RepoURL = repo
	}
	if req.GitURL != nil {
		p.GitURL = ""
		if v := strings.TrimSpace(*req.GitURL); v != "" {
			u, err := gitclone.ValidURL(v)
			if err != nil {
				return err
			}
			p.GitURL = u
		}
	}
	if req.ProdBranch != nil {
		if !branchRE.MatchString(*req.ProdBranch) || strings.Contains(*req.ProdBranch, "..") {
			return fmt.Errorf("invalid prod_branch")
		}
		p.ProdBranch = *req.ProdBranch
	}
	if p.OutputDir != "" && !relPath(p.OutputDir) {
		return fmt.Errorf("output_dir must be a relative path inside the source")
	}
	if p.BuildType != "" && !validBuildType(p.BuildType) {
		return fmt.Errorf("build_type must be auto, dockerfile, image or static")
	}
	if p.BuildType == store.BuildImage && p.Image == "" {
		return fmt.Errorf("build_type image requires an image")
	}
	if p.Port != 0 && (p.Port < 1 || p.Port > 65535) {
		return fmt.Errorf("port must be between 1 and 65535")
	}
	if p.RootDir != "" && !relPath(p.RootDir) {
		return fmt.Errorf("root_dir must be a relative path inside the source")
	}
	if p.CPULimit != nil && *p.CPULimit <= 0 {
		return fmt.Errorf("cpu_limit must be positive")
	}
	if p.MemoryLimitMB != nil && *p.MemoryLimitMB < 6 {
		return fmt.Errorf("memory_limit_mb must be at least 6")
	}
	return nil
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) {
	var req projectRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Name == nil || !store.ValidProjectName(*req.Name) {
		writeError(w, http.StatusBadRequest, "name is required: 1-40 lowercase letters, digits or dashes")
		return
	}
	p := store.Project{Name: *req.Name}
	noteAudit(r, "name", p.Name)
	if err := req.apply(&p); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	p, err := s.Store.CreateProject(r.Context(), p)
	if err != nil {
		s.storeError(w, r, err, "project")
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func (s *Server) project(w http.ResponseWriter, r *http.Request) (store.Project, bool) {
	p, err := s.Store.GetProject(r.Context(), r.PathValue("project"))
	if err != nil {
		s.storeError(w, r, err, "project")
		return store.Project{}, false
	}
	return p, true
}

func (s *Server) getProject(w http.ResponseWriter, r *http.Request) {
	if p, ok := s.project(w, r); ok {
		writeJSON(w, http.StatusOK, p)
	}
}

func (s *Server) updateProject(w http.ResponseWriter, r *http.Request) {
	p, ok := s.project(w, r)
	if !ok {
		return
	}
	var req projectRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Name != nil && *req.Name != p.Name {
		writeError(w, http.StatusBadRequest, "renaming projects is not supported")
		return
	}
	if err := req.apply(&p); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.Store.UpdateProjectSettings(r.Context(), p); err != nil {
		s.storeError(w, r, err, "project")
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// ---- deployments ----

func (s *Server) listDeployments(w http.ResponseWriter, r *http.Request) {
	p, ok := s.project(w, r)
	if !ok {
		return
	}
	limit := 20
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 && v <= 100 {
		limit = v
	}
	ds, err := s.Store.ListDeployments(r.Context(), p.ID, limit)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if ds == nil {
		ds = []store.Deployment{}
	}
	writeJSON(w, http.StatusOK, ds)
}

// createDeployment queues a deployment. Projects that build from source
// send a gzipped tarball as the body (Content-Type: application/gzip);
// image projects send no body.
func (s *Server) createDeployment(w http.ResponseWriter, r *http.Request) {
	p, ok := s.project(w, r)
	if !ok {
		return
	}
	ct := r.Header.Get("Content-Type")
	upload := ct == "application/gzip" || ct == "application/x-gzip"
	kind := store.SourceUpload
	switch {
	case p.BuildType == store.BuildImage:
		kind = store.SourceImage
	case upload:
	case p.GitURL != "":
		kind = store.SourceClone // no upload: clone the project's git URL
	default:
		writeError(w, http.StatusUnsupportedMediaType,
			"upload the source as a gzipped tarball with Content-Type: application/gzip, or set the project's git URL")
		return
	}
	needsSource := kind == store.SourceUpload

	q := r.URL.Query()
	env, key := store.EnvProduction, q.Get("preview")
	if key != "" {
		if !previewKeyRE.MatchString(key) {
			writeError(w, http.StatusBadRequest, "preview must be 1-30 lowercase letters, digits or single dashes")
			return
		}
		env = store.EnvPreview
	}
	gitRef := q.Get("git_ref")
	if kind == store.SourceClone {
		if gitRef == "" {
			gitRef = q.Get("branch")
		}
		if gitRef == "" {
			gitRef = p.ProdBranch
		}
		if !gitclone.ValidRef(gitRef) {
			writeError(w, http.StatusBadRequest, "invalid branch")
			return
		}
	}
	dep, err := s.Store.CreateDeployment(r.Context(), store.Deployment{
		ProjectID: p.ID, Environment: env, PreviewKey: key, SourceKind: kind,
		GitSHA: q.Get("git_sha"), GitRef: gitRef,
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	failDep := func(msg string) {
		_ = s.Store.UpdateDeployment(context.WithoutCancel(r.Context()), dep.ID, store.DeploymentUpdate{
			Status: store.Ptr(store.StatusFailed), Error: &msg,
		})
	}

	if needsSource {
		if code, err := s.saveSource(w, r, dep.ID); err != nil {
			failDep(err.Error())
			if code == http.StatusInternalServerError {
				s.internalError(w, r, err)
			} else {
				writeError(w, code, err.Error())
			}
			return
		}
	}
	if err := s.Deployer.Enqueue(dep.ID); err != nil {
		failDep(err.Error())
		_ = os.Remove(filepath.Join(s.SourceDir, dep.ID+".tar.gz"))
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, dep)
}

// saveSource streams the upload to disk, checking size and gzip magic.
func (s *Server) saveSource(w http.ResponseWriter, r *http.Request, id string) (int, error) {
	if err := os.MkdirAll(s.SourceDir, 0o750); err != nil {
		return http.StatusInternalServerError, err
	}
	body := bufio.NewReader(http.MaxBytesReader(w, r.Body, s.MaxUploadBytes))
	magic, err := body.Peek(2)
	if err != nil || magic[0] != 0x1f || magic[1] != 0x8b {
		return http.StatusBadRequest, errors.New("body is not gzip data")
	}
	final := filepath.Join(s.SourceDir, id+".tar.gz")
	tmp := final + ".part"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return http.StatusInternalServerError, err
	}
	_, err = io.Copy(f, body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return http.StatusRequestEntityTooLarge,
				fmt.Errorf("source upload exceeds %d MiB; exclude build output and dependencies", s.MaxUploadBytes>>20)
		}
		return http.StatusBadRequest, fmt.Errorf("upload interrupted: %w", err)
	}
	if err := os.Rename(tmp, final); err != nil {
		return http.StatusInternalServerError, err
	}
	return 0, nil
}

func (s *Server) getDeployment(w http.ResponseWriter, r *http.Request) {
	d, err := s.Store.GetDeployment(r.Context(), r.PathValue("id"))
	if err != nil {
		s.storeError(w, r, err, "deployment")
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// deploymentEvents streams a deployment's build log as Server-Sent Events:
// one "log" event per line, then a final "status" event with the
// deployment once it has finished.
func (s *Server) deploymentEvents(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	if _, err := s.Store.GetDeployment(ctx, id); err != nil {
		s.storeError(w, r, err, "deployment")
		return
	}
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()

	// The log is finished once its writer closed. A deployment can reach a
	// terminal status before that (the deployer marks it ready, then logs
	// the switch), and one rejected at upload never gets a log at all.
	finished := func() bool {
		if s.Logs.Done(id) {
			return true
		}
		d, err := s.Store.GetDeployment(ctx, id)
		return err != nil || (store.Terminal(d.Status) && !s.Logs.Exists(id))
	}
	err := s.Logs.Follow(ctx, id, finished, func(line string) error {
		// A bare \r is a line break in SSE; progress bars emit them.
		line = strings.ReplaceAll(line, "\r", "")
		if _, err := fmt.Fprintf(w, "event: log\ndata: %s\n\n", line); err != nil {
			return err
		}
		return rc.Flush()
	})
	if err != nil {
		return // client went away
	}
	d, err := s.Store.GetDeployment(ctx, id)
	if err != nil {
		return
	}
	b, _ := json.Marshal(d)
	fmt.Fprintf(w, "event: status\ndata: %s\n\n", b)
	_ = rc.Flush()
}

// runtimeLogs streams the live production container's output as text.
func (s *Server) runtimeLogs(w http.ResponseWriter, r *http.Request) {
	p, ok := s.project(w, r)
	if !ok {
		return
	}
	active, err := s.Store.ActiveDeployments(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	var containerID string
	for _, d := range active { // oldest first; keep the newest
		if d.ProjectID == p.ID && d.Environment == store.EnvProduction && d.ContainerID != "" {
			containerID = d.ContainerID
		}
	}
	if containerID == "" {
		writeError(w, http.StatusNotFound, "project has no running production deployment")
		return
	}
	follow := r.URL.Query().Get("follow") == "1" || r.URL.Query().Get("follow") == "true"
	tail := 200
	if v, err := strconv.Atoi(r.URL.Query().Get("tail")); err == nil {
		tail = v
	}
	logs, err := s.Runtime.ContainerLogs(r.Context(), containerID, follow, tail)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	defer logs.Close()

	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	buf := make([]byte, 32<<10)
	for {
		n, err := logs.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			_ = rc.Flush()
		}
		if err != nil {
			return
		}
	}
}

// ---- env vars ----

func scopeParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	scope := r.URL.Query().Get("scope")
	if scope == "" {
		scope = store.EnvProduction
	}
	if scope != store.EnvProduction && scope != store.EnvPreview {
		writeError(w, http.StatusBadRequest, "scope must be production or preview")
		return "", false
	}
	return scope, true
}

func (s *Server) listEnv(w http.ResponseWriter, r *http.Request) {
	p, ok := s.project(w, r)
	if !ok {
		return
	}
	scope, ok := scopeParam(w, r)
	if !ok {
		return
	}
	vars, err := s.Store.ListEnvVars(r.Context(), s.Box, p.ID, scope)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if vars == nil {
		vars = []store.EnvVar{}
	}
	writeJSON(w, http.StatusOK, vars)
}

func (s *Server) setEnv(w http.ResponseWriter, r *http.Request) {
	p, ok := s.project(w, r)
	if !ok {
		return
	}
	scope, ok := scopeParam(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	if !store.ValidEnvKey(key) {
		writeError(w, http.StatusBadRequest, "invalid env var name: use letters, digits and _, not starting with a digit")
		return
	}
	var body struct {
		Value *string `json:"value"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Value == nil {
		writeError(w, http.StatusBadRequest, `body must be {"value": "..."}`)
		return
	}
	if err := s.Store.SetEnvVar(r.Context(), s.Box, p.ID, scope, key, *body.Value); err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, store.EnvVar{Key: key, Value: *body.Value, Scope: scope})
}

func (s *Server) deleteEnv(w http.ResponseWriter, r *http.Request) {
	p, ok := s.project(w, r)
	if !ok {
		return
	}
	scope, ok := scopeParam(w, r)
	if !ok {
		return
	}
	if err := s.Store.DeleteEnvVar(r.Context(), p.ID, scope, r.PathValue("key")); err != nil {
		s.storeError(w, r, err, "env var")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
