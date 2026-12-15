package router

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite golden files")

func golden(t *testing.T, name string, v any) {
	t.Helper()
	got, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	path := filepath.Join("testdata", name+".golden.json")
	if *update {
		os.MkdirAll("testdata", 0o755)
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test ./internal/router -update to create)", err)
	}
	if string(got) != string(want) {
		t.Fatalf("%s mismatch.\n--- got\n%s\n--- want\n%s", path, got, want)
	}
}

var testRoutes = []Route{
	{Host: "web.apps.example.com", Upstream: "127.0.0.1:41001"},
	{Host: "parcel.example.com", Upstream: "127.0.0.1:7070", Stream: true},
	{Host: "api.apps.example.com", Upstream: "127.0.0.1:41002"},
	{Host: "docs.apps.example.com", Root: "/var/lib/parcel-static/dpl_1", SPA: true},
}

func TestBuildConfigGolden(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts Options
	}{
		{"acme", Options{AdminURL: "http://127.0.0.1:2019", TLS: TLSAcme, ACMEEmail: "ops@example.com", HTTPPort: 80, HTTPSPort: 443}},
		{"internal", Options{AdminURL: "http://127.0.0.1:2019", TLS: TLSInternal, HTTPPort: 80, HTTPSPort: 443}},
		{"off", Options{AdminURL: "http://localhost:2999", TLS: TLSOff, HTTPPort: 8080, HTTPSPort: 443}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := BuildConfig(tc.opts, testRoutes)
			if err != nil {
				t.Fatal(err)
			}
			golden(t, tc.name, cfg)
		})
	}
}

func TestBuildConfigErrors(t *testing.T) {
	ok := Options{AdminURL: "http://127.0.0.1:2019", TLS: TLSOff, HTTPPort: 80}
	dup := []Route{{Host: "a", Upstream: "x"}, {Host: "a", Upstream: "y"}}
	if _, err := BuildConfig(ok, dup); err == nil {
		t.Error("duplicate hosts accepted")
	}
	if _, err := BuildConfig(ok, []Route{{Host: "a", Upstream: "x", Root: "/r"}}); err == nil {
		t.Error("route with root and upstream accepted")
	}
	if _, err := BuildConfig(ok, []Route{{Host: "a"}}); err == nil {
		t.Error("route with no target accepted")
	}
	bad := ok
	bad.TLS = "sometimes"
	if _, err := BuildConfig(bad, nil); err == nil {
		t.Error("bad TLS mode accepted")
	}
	bad = ok
	bad.AdminURL = "::nope"
	if _, err := BuildConfig(bad, nil); err == nil {
		t.Error("bad admin URL accepted")
	}
}

func TestApplyPostsToLoad(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/load" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		json.NewDecoder(r.Body).Decode(&got)
	}))
	defer srv.Close()

	c := NewCaddy(Options{AdminURL: srv.URL, TLS: TLSOff, HTTPPort: 80})
	if err := c.Apply(context.Background(), testRoutes[:1]); err != nil {
		t.Fatal(err)
	}
	// The admin listener must be preserved, or loading would move it.
	if got["admin"].(map[string]any)["listen"] != strings.TrimPrefix(srv.URL, "http://") {
		t.Fatalf("admin listen = %v", got["admin"])
	}
}

func TestApplySurfacesCaddyError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":"loading config: bad dial address"}`))
	}))
	defer srv.Close()
	err := NewCaddy(Options{AdminURL: srv.URL, TLS: TLSOff, HTTPPort: 80}).Apply(context.Background(), nil)
	if err == nil || !strings.Contains(err.Error(), "bad dial address") {
		t.Fatalf("err = %v", err)
	}
}
