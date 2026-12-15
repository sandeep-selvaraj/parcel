package web

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandlerServesAssetsAndFallsBackToIndex(t *testing.T) {
	h := Handler()
	for path, want := range map[string]string{
		"/":                     "<main id=\"app\"",
		"/projects/web/domains": "<main id=\"app\"",
		"/deployments/dep_123":  "<main id=\"app\"",
		"/app.js":               "streamEvents",
		"/app.css":              "--accent",
		"/../../etc/passwd":     "<main id=\"app\"",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: code %d, body missing %q", path, rec.Code, want)
		}
		if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "script-src 'self'") {
			t.Errorf("%s: missing CSP", path)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/", nil))
	if rec.Code != 405 {
		t.Errorf("POST: code %d", rec.Code)
	}
}
