package tunnel

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sandeep-selvaraj/parcel/internal/runtime"
	"github.com/sandeep-selvaraj/parcel/internal/store"
)

// fakeCF is a tiny in-memory Cloudflare API.
type fakeCF struct {
	mu      sync.Mutex
	zones   []Zone
	records map[string][]Record // by zone ID
	ingress any
	nextID  int
	auth    string
}

func (f *fakeCF) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = r.Header.Get("Authorization")
	ok := func(result any) {
		json.NewEncoder(w).Encode(map[string]any{"success": true, "errors": []any{}, "result": result,
			"result_info": map[string]int{"page": 1, "total_pages": 1}})
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.Method == "PUT" && len(parts) == 5 && parts[2] == "cfd_tunnel" && parts[4] == "configurations":
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		f.ingress = body["config"]
		ok(map[string]any{})
	case r.Method == "GET" && len(parts) == 4 && parts[2] == "cfd_tunnel":
		ok(map[string]any{"name": "home", "status": "healthy", "connections": []any{map[string]string{"colo_name": "ams"}, map[string]string{"colo_name": "fra"}}})
	case r.Method == "GET" && r.URL.Path == "/zones":
		ok(f.zones)
	case len(parts) >= 3 && parts[0] == "zones" && parts[2] == "dns_records":
		zone := parts[1]
		switch r.Method {
		case "GET":
			var out []Record
			for _, rec := range f.records[zone] {
				if n := r.URL.Query().Get("name"); n != "" && n != rec.Name {
					continue
				}
				if c := r.URL.Query().Get("comment.exact"); c != "" && c != rec.Comment {
					continue
				}
				out = append(out, rec)
			}
			ok(out)
		case "POST":
			var rec Record
			json.NewDecoder(r.Body).Decode(&rec)
			f.nextID++
			rec.ID = fmt.Sprint("rec", f.nextID)
			f.records[zone] = append(f.records[zone], rec)
			ok(rec)
		case "DELETE":
			id := parts[3]
			kept := f.records[zone][:0]
			for _, rec := range f.records[zone] {
				if rec.ID != id {
					kept = append(kept, rec)
				}
			}
			f.records[zone] = kept
			ok(map[string]string{"id": id})
		}
	default:
		w.WriteHeader(404)
		fmt.Fprint(w, `{"success":false,"errors":[{"code":7003,"message":"Could not route"}]}`)
	}
}

func (f *fakeCF) names(zone string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.records[zone] {
		out = append(out, r.Name)
	}
	return out
}

type fakeRT struct {
	mu      sync.Mutex
	running map[string]runtime.ContainerSpec
	runs    int
}

func (f *fakeRT) PullImage(context.Context, string) error { return nil }
func (f *fakeRT) RunContainer(_ context.Context, s runtime.ContainerSpec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.running[s.Name] = s
	f.runs++
	return s.Name, nil
}
func (f *fakeRT) InspectContainer(_ context.Context, id string) (runtime.ContainerInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.running[id]
	if !ok {
		return runtime.ContainerInfo{}, runtime.ErrNotFound
	}
	return runtime.ContainerInfo{ID: id, State: "running", Running: true, Labels: s.Labels}, nil
}
func (f *fakeRT) RemoveContainer(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.running, id)
	return nil
}

func token(t *testing.T) string {
	b, _ := json.Marshal(Token{AccountTag: "acc1", TunnelID: "6ff42ae2-765d-4adf-8112-31c55c1551ef", Secret: "c2VjcmV0"})
	return base64.StdEncoding.EncodeToString(b)
}

func setup(t *testing.T) (*Manager, *fakeCF, *fakeRT, *store.Store) {
	t.Helper()
	cf := &fakeCF{
		zones:   []Zone{{ID: "z1", Name: "example.com"}, {ID: "z2", Name: "other.org"}},
		records: map[string][]Record{"z1": {{ID: "keep", Type: "A", Name: "taken.example.com", Content: "198.51.100.1"}}},
	}
	srv := httptest.NewServer(cf)
	t.Cleanup(srv.Close)
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	raw := token(t)
	tok, err := ParseToken(raw)
	if err != nil {
		t.Fatal(err)
	}
	rt := &fakeRT{running: map[string]runtime.ContainerSpec{}}
	m := &Manager{
		CF: &Cloudflare{API: srv.URL, Token: "cf-api"}, Token: tok, RawToken: raw, RT: rt,
		Image: "cloudflare/cloudflared:latest", Origin: "http://127.0.0.1:80", Store: st,
		AppsDomain: "example.com", APIDomain: "parcel.example.com",
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	return m, cf, rt, st
}

func TestStartAndDNSSync(t *testing.T) {
	ctx := context.Background()
	m, cf, rt, st := setup(t)
	p, _ := st.CreateProject(ctx, store.Project{Name: "web"})
	st.AddDomain(ctx, p.ID, "www.other.org")
	st.AddDomain(ctx, p.ID, "taken.example.com")
	st.AddDomain(ctx, p.ID, "shop.elsewhere.net")

	err := m.Start(ctx)
	if err == nil || !strings.Contains(err.Error(), "2 hostname(s) not routed: shop.elsewhere.net, taken.example.com") {
		t.Fatalf("Start = %v", err)
	}
	if cf.auth != "Bearer cf-api" {
		t.Errorf("auth = %q", cf.auth)
	}
	ing, _ := json.Marshal(cf.ingress)
	if string(ing) != `{"ingress":[{"service":"http://127.0.0.1:80"}]}` {
		t.Errorf("ingress = %s", ing)
	}
	spec := rt.running[ContainerName]
	if spec.Network != "host" || spec.Env[0] != "TUNNEL_TOKEN="+m.RawToken || strings.Contains(strings.Join(spec.Cmd, " "), m.RawToken) {
		t.Errorf("container = %+v", spec)
	}
	if got := strings.Join(cf.names("z1"), ","); got != "taken.example.com,*.example.com,parcel.example.com" {
		t.Errorf("example.com records = %s", got)
	}
	if got := strings.Join(cf.names("z2"), ","); got != "www.other.org" {
		t.Errorf("other.org records = %s", got)
	}
	cf.mu.Lock()
	rec := cf.records["z2"][0]
	cf.mu.Unlock()
	if rec.Type != "CNAME" || rec.Content != m.Token.TunnelID+".cfargotunnel.com" || !rec.Proxied ||
		!strings.HasPrefix(rec.Comment, "managed by parcel") {
		t.Errorf("record = %+v", rec)
	}
	errs := m.Status(ctx).DNSErrors
	if !strings.Contains(errs["taken.example.com"], "already has a A record") ||
		!strings.Contains(errs["shop.elsewhere.net"], "isn't in a zone") {
		t.Errorf("dns errors = %v", errs)
	}

	// Idempotent; removing a domain removes only Parcel's record.
	st.DeleteDomain(ctx, p.ID, "www.other.org")
	st.DeleteDomain(ctx, p.ID, "taken.example.com")
	st.DeleteDomain(ctx, p.ID, "shop.elsewhere.net")
	if err := m.SyncDNS(ctx); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cf.names("z2"), ","); got != "" {
		t.Errorf("stale record kept: %s", got)
	}
	if got := strings.Join(cf.names("z1"), ","); got != "taken.example.com,*.example.com,parcel.example.com" {
		t.Errorf("example.com records = %s", got)
	}

	// The container is left alone while healthy, recreated for a new token.
	m.EnsureContainer(ctx)
	if rt.runs != 1 {
		t.Errorf("runs = %d", rt.runs)
	}
	m.RawToken += "x"
	m.EnsureContainer(ctx)
	if rt.runs != 2 {
		t.Errorf("runs after token change = %d", rt.runs)
	}

	s := m.Status(ctx)
	if s.State != "healthy" || s.Connections != 2 || s.Container != "running" || m.Ping(ctx) != nil {
		t.Errorf("status = %+v", s)
	}
}

func TestCheckVerifiesByCreatingRecord(t *testing.T) {
	ctx := context.Background()
	m, cf, _, _ := setup(t)
	if err := m.Check(ctx, "app.other.org", ""); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cf.names("z2"), ","); got != "app.other.org" {
		t.Errorf("records = %s", got)
	}
	if err := m.Check(ctx, "app.other.org", ""); err != nil {
		t.Fatal("second check:", err)
	}
	if err := m.Check(ctx, "taken.example.com", ""); err == nil {
		t.Fatal("conflicting record accepted")
	}
}

func TestSubdomainAppsDomainWarnsAboutCertificates(t *testing.T) {
	m, _, _, _ := setup(t)
	m.AppsDomain = "apps.example.com"
	err := m.SyncDNS(context.Background())
	if err == nil || !strings.Contains(m.Status(context.Background()).DNSErrors["*.apps.example.com"], "Advanced Certificate") {
		t.Fatalf("err = %v, dns = %v", err, m.dnsErrors())
	}
}

func TestParseToken(t *testing.T) {
	if _, err := ParseToken(token(t)); err != nil {
		t.Fatal(err)
	}
	raw := strings.TrimRight(token(t), "=")
	if _, err := ParseToken(raw); err != nil {
		t.Fatal("unpadded:", err)
	}
	for _, bad := range []string{"", "not base64!", base64.StdEncoding.EncodeToString([]byte(`{"a":"x"}`))} {
		if _, err := ParseToken(bad); err == nil {
			t.Errorf("ParseToken(%q) succeeded", bad)
		}
	}
}

func TestCloudflareErrors(t *testing.T) {
	m, _, _, _ := setup(t)
	_, err := m.CF.do(context.Background(), "GET", "/nope", nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "Could not route (code 7003)") {
		t.Fatalf("err = %v", err)
	}
}
