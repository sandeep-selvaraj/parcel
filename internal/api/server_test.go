package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

type fakePinger struct{ err error }

func (f fakePinger) Ping(context.Context) error { return f.err }

func TestHealthz(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	tests := []struct {
		name       string
		dbErr      error
		dockerErr  error
		wantCode   int
		wantStatus string
	}{
		{"healthy", nil, nil, http.StatusOK, "ok"},
		{"db down", errors.New("disk I/O error"), nil, http.StatusServiceUnavailable, "degraded"},
		{"docker down", nil, errors.New("docker unreachable"), http.StatusServiceUnavailable, "degraded"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := New(map[string]Pinger{
				"database": fakePinger{tt.dbErr},
				"docker":   fakePinger{tt.dockerErr},
			}, log).Handler()
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))

			if rec.Code != tt.wantCode {
				t.Fatalf("code = %d, want %d", rec.Code, tt.wantCode)
			}
			var body healthResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.Status != tt.wantStatus {
				t.Fatalf("status = %q, want %q", body.Status, tt.wantStatus)
			}
			if tt.dockerErr != nil && body.Checks["docker"] != tt.dockerErr.Error() {
				t.Fatalf("docker check = %q, want the error message", body.Checks["docker"])
			}
			if tt.dockerErr != nil && body.Checks["database"] != "ok" {
				t.Fatalf("database check = %q, want ok", body.Checks["database"])
			}
		})
	}
}

func TestHealthzRejectsWrongMethod(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rec := httptest.NewRecorder()
	New(map[string]Pinger{"database": fakePinger{}}, log).Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/healthz", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("code = %d, want 405", rec.Code)
	}
}
