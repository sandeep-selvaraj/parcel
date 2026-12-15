package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/sandeep-selvaraj/parcel/internal/services"
	"github.com/sandeep-selvaraj/parcel/internal/store"
)

// ServiceManager runs databases (implemented by services.Manager).
type ServiceManager interface {
	Create(ctx context.Context, req services.CreateRequest) (store.Service, error)
	Retry(ctx context.Context, idOrName string) (store.Service, error)
	Delete(ctx context.Context, idOrName string, force bool) error
	StartBackup(ctx context.Context, idOrName string) (store.Backup, error)
	Restore(ctx context.Context, serviceID, backupID string) (store.Backup, error)
	DeleteBackup(ctx context.Context, serviceID, backupID string) error
	BackupFile(ctx context.Context, serviceID, backupID string) (*os.File, store.Backup, func(), error)
}

// ---- redeploy ----

func (s *Server) redeploy(w http.ResponseWriter, r *http.Request) {
	p, ok := s.project(w, r)
	if !ok {
		return
	}
	dep, err := s.Deployer.Redeploy(r.Context(), p.ID, r.URL.Query().Get("preview"))
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, dep)
}

// ---- services ----

// ServiceResponse is a service with how apps reach it and who uses it.
type ServiceResponse struct {
	store.Service
	Host   string       `json:"host"`
	Port   int          `json:"port"`
	EnvVar string       `json:"env_var"`
	Links  []store.Link `json:"links"`
}

func (s *Server) serviceResponse(ctx context.Context, sv store.Service) (ServiceResponse, error) {
	links, err := s.Store.ListLinks(ctx, sv.ID, "")
	if err != nil {
		return ServiceResponse{}, err
	}
	if links == nil {
		links = []store.Link{}
	}
	return ServiceResponse{Service: sv, Host: services.ContainerName(sv.Name), Port: services.Port(sv.Kind),
		EnvVar: services.EnvVar(sv.Kind), Links: links}, nil
}

// service resolves {service}, writing an error response if it can't.
func (s *Server) service(w http.ResponseWriter, r *http.Request) (store.Service, bool) {
	if s.Services == nil {
		writeError(w, http.StatusNotFound, "services are not enabled")
		return store.Service{}, false
	}
	sv, err := s.Store.GetService(r.Context(), r.PathValue("service"))
	if err != nil {
		s.storeError(w, r, err, "service")
		return store.Service{}, false
	}
	return sv, true
}

func (s *Server) listServices(w http.ResponseWriter, r *http.Request) {
	svs, err := s.Store.ListServices(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]ServiceResponse, 0, len(svs))
	for _, sv := range svs {
		resp, err := s.serviceResponse(r.Context(), sv)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		out = append(out, resp)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) createService(w http.ResponseWriter, r *http.Request) {
	if s.Services == nil {
		writeError(w, http.StatusNotFound, "services are not enabled")
		return
	}
	var body struct {
		Name                string `json:"name"`
		Kind                string `json:"kind"`
		Version             string `json:"version"`
		MemoryLimitMB       *int   `json:"memory_limit_mb"`
		BackupIntervalHours *int   `json:"backup_interval_hours"`
		BackupKeep          int    `json:"backup_keep"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	noteAudit(r, "name", body.Name)
	noteAudit(r, "kind", body.Kind)
	sv, err := s.Services.Create(r.Context(), services.CreateRequest{
		Name: body.Name, Kind: body.Kind, Version: body.Version, MemoryLimitMB: body.MemoryLimitMB,
		BackupIntervalHours: body.BackupIntervalHours, BackupKeep: body.BackupKeep,
	})
	if err != nil {
		s.serviceError(w, r, err)
		return
	}
	resp, err := s.serviceResponse(r.Context(), sv)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, resp)
}

// serviceError maps manager errors: not found 404, conflicts 409, and
// anything else is a message the user can act on.
func (s *Server) serviceError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, store.ErrConflict):
		writeError(w, http.StatusConflict, err.Error())
	default:
		s.Log.Warn("service request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		writeError(w, http.StatusBadRequest, err.Error())
	}
}

func (s *Server) getService(w http.ResponseWriter, r *http.Request) {
	sv, ok := s.service(w, r)
	if !ok {
		return
	}
	resp, err := s.serviceResponse(r.Context(), sv)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) updateService(w http.ResponseWriter, r *http.Request) {
	sv, ok := s.service(w, r)
	if !ok {
		return
	}
	var body struct {
		BackupIntervalHours *int `json:"backup_interval_hours"`
		BackupKeep          *int `json:"backup_keep"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.BackupIntervalHours != nil {
		sv.BackupIntervalHours = *body.BackupIntervalHours
	}
	if body.BackupKeep != nil {
		sv.BackupKeep = *body.BackupKeep
	}
	if err := s.Store.UpdateServiceSettings(r.Context(), sv); err != nil {
		s.serviceError(w, r, err)
		return
	}
	s.getService(w, r)
}

func (s *Server) deleteService(w http.ResponseWriter, r *http.Request) {
	sv, ok := s.service(w, r)
	if !ok {
		return
	}
	force := r.URL.Query().Get("force") == "true"
	// Finish even if the client disconnects halfway.
	if err := s.Services.Delete(context.WithoutCancel(r.Context()), sv.ID, force); err != nil {
		s.serviceError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) retryService(w http.ResponseWriter, r *http.Request) {
	sv, ok := s.service(w, r)
	if !ok {
		return
	}
	sv, err := s.Services.Retry(r.Context(), sv.ID)
	if err != nil {
		s.serviceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, sv)
}

func (s *Server) serviceCredentials(w http.ResponseWriter, r *http.Request) {
	sv, ok := s.service(w, r)
	if !ok {
		return
	}
	sv, err := s.Store.GetServiceSecret(r.Context(), s.Box, sv.ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, services.CredentialsFor(sv))
}

func (s *Server) linkService(w http.ResponseWriter, r *http.Request) {
	sv, ok := s.service(w, r)
	if !ok {
		return
	}
	var body struct {
		Project   string `json:"project"`
		EnvPrefix string `json:"env_prefix"`
		Scope     string `json:"scope"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	p, err := s.Store.GetProject(r.Context(), body.Project)
	if err != nil {
		s.storeError(w, r, err, "project")
		return
	}
	if body.Scope == "" {
		body.Scope = store.LinkAll
	}
	if err := s.Store.LinkService(r.Context(), sv.ID, p.ID, body.EnvPrefix, body.Scope); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// Two links setting the same variable would silently shadow each other.
	links, err := s.Store.ListLinks(r.Context(), "", p.ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	for _, l := range links {
		if l.ServiceID != sv.ID && l.EnvPrefix+services.EnvVar(l.ServiceKind) == body.EnvPrefix+services.EnvVar(sv.Kind) {
			_ = s.Store.UnlinkService(r.Context(), sv.ID, p.ID)
			writeError(w, http.StatusConflict, fmt.Sprintf("%s already sets %s%s in %s; use a different env_prefix",
				l.ServiceName, body.EnvPrefix, services.EnvVar(sv.Kind), p.Name))
			return
		}
	}
	s.getService(w, r)
}

func (s *Server) unlinkService(w http.ResponseWriter, r *http.Request) {
	sv, ok := s.service(w, r)
	if !ok {
		return
	}
	p, err := s.Store.GetProject(r.Context(), r.PathValue("project"))
	if err != nil {
		s.storeError(w, r, err, "project")
		return
	}
	if err := s.Store.UnlinkService(r.Context(), sv.ID, p.ID); err != nil {
		s.storeError(w, r, err, "link")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) projectServices(w http.ResponseWriter, r *http.Request) {
	p, ok := s.project(w, r)
	if !ok {
		return
	}
	links, err := s.Store.ListLinks(r.Context(), "", p.ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if links == nil {
		links = []store.Link{}
	}
	writeJSON(w, http.StatusOK, links)
}

// ---- backups ----

func (s *Server) listBackups(w http.ResponseWriter, r *http.Request) {
	sv, ok := s.service(w, r)
	if !ok {
		return
	}
	bs, err := s.Store.ListBackups(r.Context(), sv.ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if bs == nil {
		bs = []store.Backup{}
	}
	writeJSON(w, http.StatusOK, bs)
}

func (s *Server) createBackup(w http.ResponseWriter, r *http.Request) {
	sv, ok := s.service(w, r)
	if !ok {
		return
	}
	b, err := s.Services.StartBackup(r.Context(), sv.ID)
	if err != nil {
		s.serviceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, b)
}

func (s *Server) restoreBackup(w http.ResponseWriter, r *http.Request) {
	sv, ok := s.service(w, r)
	if !ok {
		return
	}
	// A restore must not stop halfway because the browser tab closed.
	safety, err := s.Services.Restore(context.WithoutCancel(r.Context()), sv.ID, r.PathValue("backup"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "backup not found")
		return
	}
	if err != nil {
		s.Log.Error("restore failed", "service", sv.Name, "backup", r.PathValue("backup"), "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "safety_backup": safety})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"restored": r.PathValue("backup"), "safety_backup": safety})
}

func (s *Server) deleteBackup(w http.ResponseWriter, r *http.Request) {
	sv, ok := s.service(w, r)
	if !ok {
		return
	}
	if err := s.Services.DeleteBackup(r.Context(), sv.ID, r.PathValue("backup")); err != nil {
		s.serviceError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) downloadBackup(w http.ResponseWriter, r *http.Request) {
	sv, ok := s.service(w, r)
	if !ok {
		return
	}
	f, b, cleanup, err := s.Services.BackupFile(r.Context(), sv.ID, r.PathValue("backup"))
	if err != nil {
		s.serviceError(w, r, err)
		return
	}
	defer cleanup()
	defer f.Close()
	_, ext, _ := strings.Cut(filepath.Base(f.Name()), ".")
	name := fmt.Sprintf("%s-%s.%s", sv.Name, strings.NewReplacer(":", "", "-", "", ".", "").Replace(b.CreatedAt)[:15], ext)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	if b.SHA256 != "" {
		w.Header().Set("X-Checksum-Sha256", b.SHA256)
	}
	if st, err := f.Stat(); err == nil {
		w.Header().Set("Content-Length", fmt.Sprint(st.Size()))
	}
	_, _ = io.Copy(w, f)
}
