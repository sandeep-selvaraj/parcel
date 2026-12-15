package api

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/sandeep-selvaraj/parcel/internal/store"
)

// as returns a copy of e that authenticates with token.
func (e *env) as(token string) *env {
	c := *e
	c.token = token
	return &c
}

func TestUsersRolesAndAudit(t *testing.T) {
	e := newEnv(t)

	var created createUserResponse
	e.json("POST", "/api/v1/users", map[string]string{"email": "Dev@Example.com"}, 201, &created)
	if created.User.Role != store.RoleMember || created.User.Email != "dev@example.com" || !strings.HasPrefix(created.Token, store.TokenPrefix) {
		t.Fatalf("created = %+v", created)
	}
	e.json("POST", "/api/v1/users", map[string]string{"email": "dev@example.com"}, 409, nil)
	e.json("POST", "/api/v1/users", map[string]string{"email": "x@example.com", "role": "admin"}, 400, nil)

	member := e.as(created.Token)
	var me store.User
	member.json("GET", "/api/v1/whoami", nil, 200, &me)
	if me.Role != store.RoleMember {
		t.Fatalf("whoami = %+v", me)
	}
	// Members deploy and configure, but can't manage people or delete databases.
	member.json("POST", "/api/v1/projects", map[string]string{"name": "web"}, 201, nil)
	member.json("GET", "/api/v1/users", nil, 403, nil)
	member.json("POST", "/api/v1/users", map[string]string{"email": "y@example.com"}, 403, nil)
	member.json("GET", "/api/v1/audit", nil, 403, nil)
	member.json("DELETE", "/api/v1/services/anything", nil, 403, nil)

	// Tokens are self-service.
	var tok struct{ Token string }
	member.json("POST", "/api/v1/tokens", map[string]string{"name": "ci"}, 201, &tok)
	var toks []tokenResponse
	member.json("GET", "/api/v1/tokens", nil, 200, &toks)
	if len(toks) != 2 || toks[0].Name != "ci" || toks[0].Current || !toks[1].Current {
		t.Fatalf("tokens = %+v", toks)
	}
	// One user can't revoke another's token.
	e.json("DELETE", "/api/v1/tokens/"+toks[0].ID, nil, 404, nil)
	member.json("DELETE", "/api/v1/tokens/"+toks[0].ID, nil, 204, nil)
	e.as(tok.Token).json("GET", "/api/v1/whoami", nil, 401, nil)

	// The last owner can't be demoted or removed.
	var users []store.UserSummary
	e.json("GET", "/api/v1/users", nil, 200, &users)
	if len(users) != 2 || users[0].Email != "owner@example.com" || users[1].Tokens != 1 {
		t.Fatalf("users = %+v", users)
	}
	e.json("PATCH", "/api/v1/users/owner@example.com", map[string]string{"role": "member"}, 409, nil)
	e.json("DELETE", "/api/v1/users/owner@example.com", nil, 409, nil)
	e.json("PATCH", "/api/v1/users/dev@example.com", map[string]string{"role": "owner"}, 200, nil)
	member.json("GET", "/api/v1/users", nil, 200, nil)
	e.json("PATCH", "/api/v1/users/dev@example.com", map[string]string{"role": "member"}, 200, nil)
	e.json("PATCH", "/api/v1/users/nobody@example.com", map[string]string{"role": "member"}, 404, nil)

	// Removing a user revokes their tokens.
	e.json("DELETE", "/api/v1/users/dev@example.com", nil, 204, nil)
	member.json("GET", "/api/v1/whoami", nil, 401, nil)

	var log []store.AuditEntry
	e.json("GET", "/api/v1/audit", nil, 200, &log)
	got := map[string][]store.AuditEntry{}
	for _, a := range log {
		key := a.Actor + " " + a.Action
		got[key] = append(got[key], a)
		if a.Action == "" || strings.Contains(a.Action, "GET") {
			t.Errorf("unexpected entry %+v", a)
		}
	}
	for key, want := range map[string]struct {
		target string
		status int
	}{
		"owner@example.com user.create":   {"email=dev@example.com role=member", 201},
		"dev@example.com project.create":  {"name=web", 201},
		"dev@example.com database.delete": {"service=anything", 403},
		"dev@example.com token.revoke":    {"token=" + toks[0].ID, 204},
		"dev@example.com token.create":    {"name=ci", 201},
		"owner@example.com user.delete":   {"user=dev@example.com", 204},
		"owner@example.com user.role":     {"user=dev@example.com", 200},
	} {
		found := false
		for _, a := range got[key] {
			found = found || (a.Target == want.target && a.Status == want.status && a.RemoteAddr == "127.0.0.1")
		}
		if !found {
			t.Errorf("no %q entry with target %q and status %d; have %+v", key, want.target, want.status, got[key])
		}
	}
	// Paging.
	var page []store.AuditEntry
	e.json("GET", "/api/v1/audit?limit=2", nil, 200, &page)
	var older []store.AuditEntry
	e.json("GET", "/api/v1/audit?limit=2&before="+itoa(page[1].ID), nil, 200, &older)
	if len(page) != 2 || len(older) != 2 || older[0].ID >= page[1].ID {
		t.Fatalf("paging: %+v then %+v", page, older)
	}
}

// Every route that changes something must be audited.
func TestAuditCoversMutatingRoutes(t *testing.T) {
	e := newEnv(t)
	registered := map[string]bool{}
	for _, p := range e.s.patterns {
		registered[p] = true
		if !strings.HasPrefix(p, "GET ") {
			if _, ok := auditActions[p]; !ok {
				t.Errorf("%s changes state but isn't in auditActions", p)
			}
		}
	}
	for p := range auditActions {
		if !registered[p] {
			t.Errorf("auditActions lists %s, which isn't a route", p)
		}
	}
}

func TestClientIP(t *testing.T) {
	for _, tc := range []struct{ remote, fwd, want string }{
		{"127.0.0.1:5000", "203.0.113.9, 10.0.0.1", "203.0.113.9"},
		{"[::1]:5000", "2001:db8::1", "2001:db8::1"},
		{"198.51.100.4:5000", "203.0.113.9", "198.51.100.4"}, // not from Caddy: ignore the header
		{"127.0.0.1:5000", "garbage", "127.0.0.1"},
	} {
		r := httptestRequest(tc.remote, tc.fwd)
		if got := clientIP(r); got != tc.want {
			t.Errorf("clientIP(%s, %q) = %s, want %s", tc.remote, tc.fwd, got, tc.want)
		}
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func httptestRequest(remote, fwd string) *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = remote
	if fwd != "" {
		r.Header.Set("X-Forwarded-For", fwd)
	}
	return r
}
