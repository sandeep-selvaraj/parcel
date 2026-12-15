package web

import (
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	Handler().ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "script-src 'self'") {
		t.Errorf("%s: missing CSP", path)
	}
	return rec
}

func TestHandlerFallsBackToIndex(t *testing.T) {
	for _, path := range []string{"/", "/apps/web/domains", "/projects/web", "/deployments/dep_123", "/../../etc/passwd"} {
		rec := get(t, path)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `<div id="app">`) {
			t.Errorf("%s: code %d, not the dashboard", path, rec.Code)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
			t.Errorf("%s: Cache-Control %q", path, cc)
		}
	}
	rec := httptest.NewRecorder()
	Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/", nil))
	if rec.Code != 405 {
		t.Errorf("POST: code %d", rec.Code)
	}
}

// The index references hashed bundles under /assets/, served as files and
// cached for good. Nothing may be inline: the CSP would block it.
func TestHandlerServesBuiltAssets(t *testing.T) {
	index := get(t, "/").Body.String()
	if strings.Contains(index, "<style") || strings.Contains(index, "style=") {
		t.Error("index.html has inline styles")
	}
	refs := regexp.MustCompile(`(?:src|href)="(/assets/[^"]+\.(?:js|css))"`).FindAllStringSubmatch(index, -1)
	kinds := map[string]bool{}
	for _, m := range refs {
		rec := get(t, m[1])
		if rec.Code != 200 || rec.Body.Len() == 0 {
			t.Errorf("%s: code %d, %d bytes", m[1], rec.Code, rec.Body.Len())
		}
		if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
			t.Errorf("%s: Cache-Control %q", m[1], cc)
		}
		kinds[m[1][strings.LastIndex(m[1], "."):]] = true
	}
	if !kinds[".js"] || !kinds[".css"] {
		t.Fatalf("index.html should reference a script and a stylesheet under /assets/, got %v", refs)
	}
	if rec := get(t, "/favicon.svg"); rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("favicon: code %d, Cache-Control %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
}
