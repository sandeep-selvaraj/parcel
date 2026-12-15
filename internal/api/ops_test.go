package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/store"
)

func TestMetricsEndpoints(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	var p store.Project
	e.json("POST", "/api/v1/projects", map[string]string{"name": "web"}, 201, &p)
	now := time.Now().Unix()
	var samples []store.MetricSample
	for i := int64(0); i < 10; i++ {
		ts := now - 600 + i*60
		samples = append(samples,
			store.MetricSample{TS: ts, Scope: store.ScopeHost, CPU: 1, MemBytes: 100, MemLimit: 1000, DiskUsed: 5, DiskTotal: 10},
			store.MetricSample{TS: ts, Scope: store.ScopeProject, Ref: p.ID, CPU: float64(i), MemBytes: 10, Containers: 1})
	}
	samples = append(samples, store.MetricSample{TS: now, Scope: store.ScopeProject, Ref: "prj_deleted"})
	if err := e.st.InsertMetrics(ctx, samples); err != nil {
		t.Fatal(err)
	}

	var m MetricsResponse
	e.json("GET", "/api/v1/metrics?scope=project&ref=web&range=1h", nil, 200, &m)
	if m.Name != "web" || m.Bucket != 60 || len(m.Points) != 10 || m.Points[9].CPU != 9 {
		t.Fatalf("metrics = %+v", m)
	}
	e.json("GET", "/api/v1/metrics?range=7d", nil, 200, &m)
	if m.Scope != "host" || m.Bucket != 5040 || len(m.Points) == 0 {
		t.Fatalf("host = %+v", m)
	}
	e.json("GET", "/api/v1/metrics?range=2y", nil, 400, nil)
	e.json("GET", "/api/v1/metrics?scope=project&ref=nope", nil, 404, nil)
	e.json("GET", "/api/v1/metrics?scope=disk", nil, 400, nil)

	var sum MetricsSummary
	e.json("GET", "/api/v1/metrics/summary", nil, 200, &sum)
	if sum.Host == nil || len(sum.Projects) != 1 || sum.Projects[0].Name != "web" || len(sum.Services) != 0 {
		t.Fatalf("summary = %+v", sum)
	}
}

func TestAlertChannelEndpoints(t *testing.T) {
	e := newEnv(t)
	var mu sync.Mutex
	var got []map[string]any
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		mu.Lock()
		got = append(got, m)
		mu.Unlock()
		if strings.Contains(r.URL.Path, "broken") {
			w.WriteHeader(500)
		}
	}))
	defer hook.Close()

	var ch ChannelResponse
	e.json("POST", "/api/v1/alerts/channels", map[string]string{"name": "ops", "kind": "webhook", "target": hook.URL + "/s3cret"}, 201, &ch)
	if ch.Target != strings.TrimPrefix(hook.URL, "")+"/…" || ch.Kind != "webhook" {
		t.Fatalf("channel = %+v", ch)
	}
	e.json("POST", "/api/v1/alerts/channels", map[string]string{"name": "ops", "kind": "webhook", "target": hook.URL}, 409, nil)
	e.json("POST", "/api/v1/alerts/channels", map[string]string{"name": "mail", "kind": "email", "target": "a@example.com"}, 400, nil)
	e.json("POST", "/api/v1/alerts/channels", map[string]string{"name": "Bad Name", "kind": "webhook", "target": hook.URL}, 400, nil)
	e.json("POST", "/api/v1/alerts/channels", map[string]string{"name": "broken", "kind": "slack", "target": hook.URL + "/broken"}, 201, nil)

	var list []ChannelResponse
	e.json("GET", "/api/v1/alerts/channels", nil, 200, &list)
	raw, _ := json.Marshal(list)
	if len(list) != 2 || strings.Contains(string(raw), "s3cret") {
		t.Fatalf("list leaks or wrong: %s", raw)
	}

	e.json("POST", "/api/v1/alerts/channels/ops/test", nil, 200, nil)
	resp := e.do("POST", "/api/v1/alerts/channels/broken/test", "", nil)
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 502 || !strings.Contains(string(body), "500") {
		t.Fatalf("broken test = %d %s", resp.StatusCode, body)
	}
	mu.Lock()
	if len(got) != 2 || got[0]["title"] != "Test alert from Parcel" || !strings.Contains(got[0]["body"].(string), "owner@example.com") {
		t.Fatalf("hook got %v", got)
	}
	mu.Unlock()

	// Members see alert history but can't touch channels.
	var created createUserResponse
	e.json("POST", "/api/v1/users", map[string]string{"email": "dev@example.com"}, 201, &created)
	m := e.as(created.Token)
	m.json("GET", "/api/v1/alerts", nil, 200, nil)
	m.json("GET", "/api/v1/alerts/channels", nil, 403, nil)
	m.json("POST", "/api/v1/alerts/channels/ops/test", nil, 403, nil)
	m.json("POST", "/api/v1/system/prune", nil, 403, nil)

	e.json("DELETE", "/api/v1/alerts/channels/ops", nil, 204, nil)
	e.json("DELETE", "/api/v1/alerts/channels/ops", nil, 404, nil)
}

func TestSystemAndPrune(t *testing.T) {
	e := newEnv(t)
	var sys SystemResponse
	e.json("GET", "/api/v1/system", nil, 200, &sys)
	if sys.Version != "dev" || sys.Update == nil || !sys.Update.Disabled || sys.Upkeep != nil || sys.Interval != 60 {
		t.Fatalf("system = %+v", sys)
	}
	var rep struct {
		Errors []string `json:"errors"`
	}
	e.json("POST", "/api/v1/system/prune", nil, 200, &rep)
	e.json("GET", "/api/v1/system", nil, 200, &sys)
	if sys.Upkeep == nil || len(rep.Errors) != 0 {
		t.Fatalf("after prune: %+v / %+v", sys, rep)
	}
}
