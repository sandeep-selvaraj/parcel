package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeDaemon is a minimal Engine API stand-in. Handlers are keyed by
// "METHOD /path" with the version prefix stripped.
type fakeDaemon struct {
	t          *testing.T
	apiVersion string
	handlers   map[string]http.HandlerFunc

	mu    sync.Mutex
	calls []string
}

func newFake(t *testing.T, handlers map[string]http.HandlerFunc) (*Docker, *fakeDaemon) {
	f := &fakeDaemon{t: t, apiVersion: "1.51", handlers: handlers}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return newDockerWithClient(srv.Client(), srv.URL), f
}

func (f *fakeDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if path == "/_ping" {
		w.Header().Set("Api-Version", f.apiVersion)
		w.Write([]byte("OK"))
		return
	}
	if !strings.HasPrefix(path, "/v"+maxAPIVersion+"/") {
		f.t.Errorf("request not versioned with %s: %s", maxAPIVersion, path)
	}
	path = strings.TrimPrefix(path, "/v"+maxAPIVersion)
	key := r.Method + " " + path
	f.mu.Lock()
	f.calls = append(f.calls, key)
	f.mu.Unlock()
	if h, ok := f.handlers[key]; ok {
		h(w, r)
		return
	}
	w.WriteHeader(http.StatusNotFound)
	json.NewEncoder(w).Encode(apiError{Message: "no such thing: " + key})
}

func (f *fakeDaemon) called(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == key {
			return true
		}
	}
	return false
}

func TestNegotiate(t *testing.T) {
	tests := []struct {
		server, want string
		wantErr      bool
	}{
		{"1.51", maxAPIVersion, false}, // newer daemon: cap at what we know
		{"1.43", "1.43", false},        // older daemon: use its version
		{"1.41", "1.41", false},
		{"1.40", "", true}, // too old
		{"", minAPIVersion, false},
	}
	for _, tt := range tests {
		got, err := negotiate(tt.server)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("negotiate(%q) = %q, %v; want %q, err=%v", tt.server, got, err, tt.want, tt.wantErr)
		}
	}
}

func TestCompareVersions(t *testing.T) {
	if compareVersions("1.9", "1.41") >= 0 {
		t.Error("1.9 should be < 1.41 (numeric, not lexical)")
	}
	if compareVersions("1.47", "1.47") != 0 {
		t.Error("equal versions should compare 0")
	}
}

func TestNewDockerHosts(t *testing.T) {
	for _, h := range []string{"unix:///var/run/docker.sock", "tcp://10.0.0.2:2375"} {
		if _, err := NewDocker(h); err != nil {
			t.Errorf("NewDocker(%q): %v", h, err)
		}
	}
	if _, err := NewDocker("ssh://pi@host"); err == nil {
		t.Error("expected error for unsupported scheme")
	}
}

func TestPullImageReportsInStreamError(t *testing.T) {
	d, _ := newFake(t, map[string]http.HandlerFunc{
		"POST /images/create": func(w http.ResponseWriter, r *http.Request) {
			if got := r.URL.Query().Get("fromImage") + ":" + r.URL.Query().Get("tag"); got != "registry:5000/app:v2" {
				t.Errorf("pull ref = %q", got)
			}
			w.Write([]byte(`{"status":"Pulling"}` + "\n" + `{"error":"manifest unknown"}` + "\n"))
		},
	})
	err := d.PullImage(context.Background(), "registry:5000/app:v2")
	if err == nil || !strings.Contains(err.Error(), "manifest unknown") {
		t.Fatalf("err = %v, want manifest unknown", err)
	}
}

func TestRunContainerSendsSpecAndCleansUpOnStartFailure(t *testing.T) {
	var body map[string]any
	d, f := newFake(t, map[string]http.HandlerFunc{
		"POST /containers/create": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("name") != "web-1" {
				t.Errorf("name = %q", r.URL.Query().Get("name"))
			}
			json.NewDecoder(r.Body).Decode(&body)
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"Id":"abc123"}`))
		},
		"POST /containers/abc123/start": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			w.Write([]byte(`{"message":"port is already allocated"}`))
		},
		"DELETE /containers/abc123": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		},
	})

	_, err := d.RunContainer(context.Background(), ContainerSpec{
		Name: "web-1", Image: "app:1", ContainerPort: 3000,
		Labels:      map[string]string{LabelProject: "p1"},
		MemoryBytes: 256 << 20,
	})
	if err == nil || !strings.Contains(err.Error(), "port is already allocated") {
		t.Fatalf("err = %v", err)
	}
	if !f.called("DELETE /containers/abc123") {
		t.Error("failed container was not removed")
	}

	labels := body["Labels"].(map[string]any)
	if labels[LabelManaged] != "true" || labels[LabelProject] != "p1" {
		t.Errorf("labels = %v", labels)
	}
	hc := body["HostConfig"].(map[string]any)
	binding := hc["PortBindings"].(map[string]any)["3000/tcp"].([]any)[0].(map[string]any)
	if binding["HostIp"] != "127.0.0.1" {
		t.Errorf("port must bind to loopback only, got %v", binding)
	}
	if hc["Memory"].(float64) != 256<<20 {
		t.Errorf("memory = %v", hc["Memory"])
	}
}

func TestInspectContainerHostPort(t *testing.T) {
	d, _ := newFake(t, map[string]http.HandlerFunc{
		"GET /containers/abc/json": func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"Id":"abc","Name":"/web-1","RestartCount":2,"Config":{"Image":"app:1","Labels":{"a":"b"}},
				"State":{"Status":"running","Running":true},
				"NetworkSettings":{"Ports":{"3000/tcp":[{"HostIp":"127.0.0.1","HostPort":"49153"}]}}}`))
		},
	})
	info, err := d.InspectContainer(context.Background(), "abc")
	if err != nil {
		t.Fatal(err)
	}
	if info.Name != "web-1" || !info.Running || info.HostPort != 49153 || info.RestartCount != 2 {
		t.Fatalf("info = %+v", info)
	}
}

func TestNotFoundHandling(t *testing.T) {
	d, _ := newFake(t, nil)
	ctx := context.Background()
	if _, err := d.InspectContainer(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("inspect missing: err = %v, want ErrNotFound", err)
	}
	if err := d.RemoveContainer(ctx, "missing"); err != nil {
		t.Errorf("remove missing should be a no-op, got %v", err)
	}
}

func TestEnsureNetworkCreatesWhenMissing(t *testing.T) {
	d, f := newFake(t, map[string]http.HandlerFunc{
		"POST /networks/create": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"Id":"n1"}`))
		},
	})
	if err := d.EnsureNetwork(context.Background(), "parcel"); err != nil {
		t.Fatal(err)
	}
	if !f.called("POST /networks/create") {
		t.Error("network was not created")
	}
}

func TestPingRetriesAfterDaemonUnavailable(t *testing.T) {
	up := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up {
			w.WriteHeader(http.StatusServiceUnavailable)
			// No Api-Version header and an error status: still "reachable".
			return
		}
		w.Header().Set("Api-Version", "1.47")
		w.Write([]byte("OK"))
	}))
	defer srv.Close()

	d := newDockerWithClient(srv.Client(), "http://127.0.0.1:1") // nothing listening
	if err := d.Ping(context.Background()); err == nil {
		t.Fatal("expected error when daemon is down")
	}
	d.baseURL = srv.URL // daemon comes up
	up = true
	if err := d.Ping(context.Background()); err != nil {
		t.Fatalf("ping after daemon came up: %v", err)
	}
}

func TestRunContainerPinsHostPort(t *testing.T) {
	var body map[string]any
	d, _ := newFake(t, map[string]http.HandlerFunc{
		"POST /containers/create": func(w http.ResponseWriter, r *http.Request) {
			json.NewDecoder(r.Body).Decode(&body)
			w.Write([]byte(`{"Id":"c1"}`))
		},
		"POST /containers/c1/start": func(w http.ResponseWriter, r *http.Request) {},
	})
	if _, err := d.RunContainer(context.Background(), ContainerSpec{Image: "a", ContainerPort: 80, HostPort: 41234}); err != nil {
		t.Fatal(err)
	}
	b := body["HostConfig"].(map[string]any)["PortBindings"].(map[string]any)["80/tcp"].([]any)[0].(map[string]any)
	if b["HostPort"] != "41234" {
		t.Fatalf("HostPort = %v", b["HostPort"])
	}
}

func TestImageExposedPorts(t *testing.T) {
	d, _ := newFake(t, map[string]http.HandlerFunc{
		"GET /images/parcel/web:abc/json": func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"Config":{"ExposedPorts":{"8080/tcp":{},"53/udp":{},"80/tcp":{}}}}`))
		},
	})
	ports, err := d.ImageExposedPorts(context.Background(), "parcel/web:abc")
	if err != nil {
		t.Fatal(err)
	}
	if len(ports) != 2 || ports[0] != 80 || ports[1] != 8080 {
		t.Fatalf("ports = %v, want [80 8080]", ports)
	}
}

func TestContainerLogsDemux(t *testing.T) {
	frame := func(stream byte, s string) []byte {
		n := len(s)
		return append([]byte{stream, 0, 0, 0, byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}, s...)
	}
	d, _ := newFake(t, map[string]http.HandlerFunc{
		"GET /containers/c1/logs": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("tail") != "50" {
				t.Errorf("tail = %q", r.URL.Query().Get("tail"))
			}
			w.Header().Set("Content-Type", "application/vnd.docker.multiplexed-stream")
			w.Write(frame(1, "listening on :3000\n"))
			w.Write(frame(2, "warn: slow\n"))
		},
	})
	rc, err := d.ContainerLogs(context.Background(), "c1", false, 50)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	out, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "listening on :3000\nwarn: slow\n" {
		t.Fatalf("logs = %q", out)
	}
}

func TestRemoveImage(t *testing.T) {
	d, f := newFake(t, map[string]http.HandlerFunc{
		"DELETE /images/parcel/web:abc": func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`[{"Untagged":"parcel/web:abc"}]`))
		},
	})
	if err := d.RemoveImage(context.Background(), "parcel/web:abc"); err != nil {
		t.Fatal(err)
	}
	if !f.called("DELETE /images/parcel/web:abc") {
		t.Fatal("image not deleted")
	}
	if err := d.RemoveImage(context.Background(), "parcel/gone:1"); err != nil {
		t.Fatalf("missing image should be a no-op: %v", err)
	}
}
