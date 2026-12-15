package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/sandeep-selvaraj/parcel/internal/store"
)

// currentUser returns the authenticated user.
func currentUser(r *http.Request) store.User {
	u, _ := r.Context().Value(userKey).(store.User)
	return u
}

// requireOwner rejects members.
func requireOwner(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if currentUser(r).Role != store.RoleOwner {
			writeError(w, http.StatusForbidden, "only owners can do this")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// auditActions names the routes recorded in the audit log. Every route
// that changes something must be listed (a test checks this); reads are
// only recorded when they reveal secrets.
var auditActions = map[string]string{
	"POST /api/v1/projects":                                     "project.create",
	"PATCH /api/v1/projects/{project}":                          "project.update",
	"POST /api/v1/projects/{project}/deployments":               "deploy.create",
	"PUT /api/v1/projects/{project}/env/{key}":                  "env.set",
	"DELETE /api/v1/projects/{project}/env/{key}":               "env.delete",
	"POST /api/v1/deployments/{id}/rollback":                    "deploy.rollback",
	"POST /api/v1/projects/{project}/redeploy":                  "deploy.redeploy",
	"POST /api/v1/services":                                     "database.create",
	"PATCH /api/v1/services/{service}":                          "database.update",
	"DELETE /api/v1/services/{service}":                         "database.delete",
	"POST /api/v1/services/{service}/retry":                     "database.retry",
	"GET /api/v1/services/{service}/credentials":                "database.credentials",
	"POST /api/v1/services/{service}/links":                     "database.link",
	"DELETE /api/v1/services/{service}/links/{project}":         "database.unlink",
	"POST /api/v1/services/{service}/backups":                   "backup.create",
	"GET /api/v1/services/{service}/backups/{backup}/download":  "backup.download",
	"POST /api/v1/services/{service}/backups/{backup}/restore":  "backup.restore",
	"DELETE /api/v1/services/{service}/backups/{backup}":        "backup.delete",
	"DELETE /api/v1/projects/{project}/previews/{key}":          "preview.delete",
	"POST /api/v1/projects/{project}/domains":                   "domain.add",
	"POST /api/v1/projects/{project}/domains/{hostname}/verify": "domain.verify",
	"DELETE /api/v1/projects/{project}/domains/{hostname}":      "domain.delete",
	"POST /api/v1/users":                                        "user.create",
	"PATCH /api/v1/users/{user}":                                "user.role",
	"DELETE /api/v1/users/{user}":                               "user.delete",
	"POST /api/v1/tokens":                                       "token.create",
	"DELETE /api/v1/tokens/{token}":                             "token.revoke",
	"POST /api/v1/alerts/channels":                              "alert_channel.create",
	"DELETE /api/v1/alerts/channels/{channel}":                  "alert_channel.delete",
	"POST /api/v1/alerts/channels/{channel}/test":               "alert_channel.test",
	"POST /api/v1/system/prune":                                 "system.prune",
}

var wildcardRE = regexp.MustCompile(`\{([a-z]+)\}`)

// audited records the request in the audit log once it has been handled.
func (s *Server) audited(pattern string, next http.Handler) http.Handler {
	action, ok := auditActions[pattern]
	if !ok {
		return next
	}
	var params []string
	for _, m := range wildcardRE.FindAllStringSubmatch(pattern, -1) {
		params = append(params, m[1])
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		var notes []string
		next.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), auditNotesKey, &notes)))
		var target []string
		for _, p := range params {
			target = append(target, p+"="+r.PathValue(p))
		}
		target = append(target, notes...)
		u := currentUser(r)
		err := s.Store.AddAudit(context.WithoutCancel(r.Context()), store.AuditEntry{
			ActorID: u.ID, Actor: u.Email, Action: action, Target: strings.Join(target, " "),
			Status: rec.status, RemoteAddr: clientIP(r),
		})
		if err != nil {
			s.Log.Error("write audit log", "action", action, "err", err)
		}
	})
}

const auditNotesKey ctxKey = 1

// noteAudit adds "key=value" context (a name the request created, say)
// to the request's audit entry. Never pass secrets.
func noteAudit(r *http.Request, key, value string) {
	if notes, ok := r.Context().Value(auditNotesKey).(*[]string); ok && value != "" {
		*notes = append(*notes, key+"="+value)
	}
}

// clientIP is the caller's address. X-Forwarded-For is only trusted from
// a loopback peer (Caddy on the same machine).
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" {
			first, _, _ := strings.Cut(fwd, ",")
			if f := strings.TrimSpace(first); net.ParseIP(f) != nil {
				return f
			}
		}
	}
	return host
}

// ---- users ----

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.Store.ListUsers(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, nonNil(users))
}

type createUserRequest struct {
	Email     string `json:"email"`
	Role      string `json:"role"`
	TokenName string `json:"token_name"`
}

type createUserResponse struct {
	User  store.User `json:"user"`
	Token string     `json:"token"`
}

// createUser adds a user and issues their first token, which the owner
// passes on (there are no passwords or emails).
func (s *Server) createUser(w http.ResponseWriter, r *http.Request) {
	var req createUserRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Role == "" {
		req.Role = store.RoleMember
	}
	if req.TokenName == "" {
		req.TokenName = "invite"
	}
	u, err := s.Store.CreateUser(r.Context(), req.Email, req.Role)
	if err != nil {
		s.userError(w, r, err)
		return
	}
	noteAudit(r, "email", u.Email)
	noteAudit(r, "role", u.Role)
	tok, err := s.Store.CreateAPIToken(r.Context(), u.ID, req.TokenName)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, createUserResponse{User: u, Token: tok})
}

func (s *Server) updateUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Role string `json:"role"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	u, err := s.Store.GetUser(r.Context(), r.PathValue("user"))
	if err != nil {
		s.userError(w, r, err)
		return
	}
	if err := s.Store.SetUserRole(r.Context(), u.ID, req.Role); err != nil {
		s.userError(w, r, err)
		return
	}
	u.Role = req.Role
	writeJSON(w, http.StatusOK, u)
}

func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request) {
	u, err := s.Store.GetUser(r.Context(), r.PathValue("user"))
	if err != nil {
		s.userError(w, r, err)
		return
	}
	if u.ID == currentUser(r).ID {
		writeError(w, http.StatusConflict, "you can't remove yourself; ask another owner")
		return
	}
	if err := s.Store.DeleteUser(r.Context(), u.ID); err != nil {
		s.userError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) userError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "user not found")
	case errors.Is(err, store.ErrConflict), errors.Is(err, store.ErrLastOwner):
		writeError(w, http.StatusConflict, err.Error())
	case strings.HasPrefix(err.Error(), "invalid "):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		s.internalError(w, r, err)
	}
}

// ---- tokens (always the caller's own) ----

type tokenResponse struct {
	store.Token
	Current bool `json:"current"`
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request) {
	toks, err := s.Store.ListTokens(r.Context(), currentUser(r).ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	cur, _ := s.Store.TokenIDForToken(r.Context(), bearer(r))
	out := make([]tokenResponse, len(toks))
	for i, t := range toks {
		out[i] = tokenResponse{Token: t, Current: t.ID == cur}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) createToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 64 {
		writeError(w, http.StatusBadRequest, "name is required (up to 64 characters)")
		return
	}
	noteAudit(r, "name", req.Name)
	tok, err := s.Store.CreateAPIToken(r.Context(), currentUser(r).ID, req.Name)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]string{"name": req.Name, "token": tok})
}

func (s *Server) deleteToken(w http.ResponseWriter, r *http.Request) {
	err := s.Store.DeleteToken(r.Context(), currentUser(r).ID, r.PathValue("token"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "token not found")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func bearer(r *http.Request) string {
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return strings.TrimSpace(tok)
}

// ---- audit log ----

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	entries, err := s.Store.ListAudit(r.Context(), limit, before)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, nonNil(entries))
}

// nonNil turns a nil slice into an empty one so it encodes as [].
func nonNil[T any](v []T) []T {
	if v == nil {
		return []T{}
	}
	return v
}
