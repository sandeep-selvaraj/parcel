package alerts

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/secrets"
	"github.com/sandeep-selvaraj/parcel/internal/store"
)

type hook struct {
	mu     sync.Mutex
	bodies []map[string]any
	fail   bool
}

func (h *hook) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var m map[string]any
	json.NewDecoder(r.Body).Decode(&m)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.fail {
		http.Error(w, "nope", http.StatusBadGateway)
		return
	}
	m["_path"] = r.URL.Path
	h.bodies = append(h.bodies, m)
}

func (h *hook) got() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]map[string]any(nil), h.bodies...)
}

func newNotifier(t *testing.T) (*Notifier, *store.Store, *secrets.Box) {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _ := secrets.New(make([]byte, secrets.KeySize))
	return &Notifier{
		Store: st, Box: box, DashboardURL: "https://parcel.example.com",
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, st, box
}

func TestNotifyChannelsCooldownAndResolve(t *testing.T) {
	ctx := context.Background()
	n, st, box := newNotifier(t)
	h := &hook{}
	srv := httptest.NewServer(h)
	defer srv.Close()
	for _, ch := range []store.AlertChannel{
		{Name: "hook", Kind: store.ChannelWebhook, Target: srv.URL + "/hook/s3cret"},
		{Name: "discord", Kind: store.ChannelDiscord, Target: srv.URL + "/discord"},
		{Name: "slack", Kind: store.ChannelSlack, Target: srv.URL + "/slack"},
	} {
		if _, err := st.CreateAlertChannel(ctx, box, ch); err != nil {
			t.Fatal(err)
		}
	}
	// The clock is read from delivery goroutines, so guard it.
	var clockMu sync.Mutex
	clock := time.Now()
	n.Now = func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return clock }

	ev := Event{Event: EventCrashLoop, Key: "crash:web", Title: "web is crash-looping", Body: "last lines", Link: "/projects/web"}
	if !n.Notify(ctx, ev) {
		t.Fatal("first alert suppressed")
	}
	n.Wait()
	got := h.got()
	if len(got) != 3 {
		t.Fatalf("deliveries = %v", got)
	}
	byPath := map[string]map[string]any{}
	for _, b := range got {
		byPath[b["_path"].(string)] = b
	}
	if w := byPath["/hook/s3cret"]; w["event"] != EventCrashLoop || w["level"] != "critical" ||
		w["link"] != "https://parcel.example.com/projects/web" || w["title"] != ev.Title {
		t.Errorf("webhook body = %v", w)
	}
	if d := byPath["/discord"]["content"].(string); !strings.Contains(d, "**web is crash-looping**\nlast lines\nhttps://") {
		t.Errorf("discord content = %q", d)
	}
	if s := byPath["/slack"]["text"].(string); !strings.Contains(s, "*web is crash-looping*") {
		t.Errorf("slack text = %q", s)
	}

	// Repeats within the cooldown are dropped; other keys aren't.
	clock = clock.Add(30 * time.Minute)
	if n.Notify(ctx, ev) {
		t.Error("repeat within cooldown was sent")
	}
	if !n.Notify(ctx, Event{Event: EventDiskFull, Key: "disk", Title: "disk"}) {
		t.Error("different key suppressed")
	}
	// A resolution is sent once, then the problem can alert again at once.
	resolved := Event{Event: EventCrashLoop, Key: "crash:web", Level: store.LevelResolved, Title: "web recovered"}
	if !n.Notify(ctx, resolved) {
		t.Error("resolution suppressed")
	}
	if n.Notify(ctx, resolved) {
		t.Error("second resolution sent")
	}
	if n.Notify(ctx, Event{Key: "never-alerted", Level: store.LevelResolved, Title: "x"}) {
		t.Error("resolution without an alert sent")
	}
	if !n.Notify(ctx, ev) {
		t.Error("alert after resolution suppressed")
	}
	clockMu.Lock()
	clock = clock.Add(2 * time.Hour)
	clockMu.Unlock()
	if !n.Notify(ctx, ev) {
		t.Error("alert after cooldown suppressed")
	}
	n.Wait()

	hist, _ := st.ListAlerts(ctx, 0, 0)
	if len(hist) != 5 || !hist[0].Delivered || hist[0].Error != "" {
		t.Fatalf("history = %+v", hist)
	}
}

func TestDeliveryFailureIsRecordedWithoutSecrets(t *testing.T) {
	ctx := context.Background()
	n, st, box := newNotifier(t)
	h := &hook{fail: true}
	srv := httptest.NewServer(h)
	defer srv.Close()
	st.CreateAlertChannel(ctx, box, store.AlertChannel{Name: "hook", Kind: store.ChannelWebhook, Target: srv.URL + "/s3cret"})
	ch, _ := st.GetAlertChannel(ctx, box, "hook")

	err := n.Send(ctx, ch, Event{Title: "x"})
	if err == nil || !strings.Contains(err.Error(), "502") || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("err = %v", err)
	}
	// Unreachable URLs don't leak the path either.
	ch.Target = "http://127.0.0.1:1/s3cret"
	if err := n.Send(ctx, ch, Event{Title: "x"}); err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("err = %v", err)
	}
	if MaskTarget("webhook", "https://hooks.example.com/abc/s3cret") != "https://hooks.example.com/…" {
		t.Error("mask")
	}
}

func TestNoChannelsRecordsUndelivered(t *testing.T) {
	ctx := context.Background()
	n, st, _ := newNotifier(t)
	n.Notify(ctx, Event{Key: "k", Title: "t"})
	n.Wait()
	hist, _ := st.ListAlerts(ctx, 0, 0)
	if len(hist) != 1 || hist[0].Delivered || !strings.Contains(hist[0].Error, "no alert channels") {
		t.Fatalf("history = %+v", hist)
	}
}

func TestValidateTarget(t *testing.T) {
	for _, tc := range []struct {
		kind, target string
		smtp, ok     bool
	}{
		{"webhook", "https://example.com/x", false, true},
		{"webhook", "ftp://example.com", false, false},
		{"discord", "http://discord.com/api/webhooks/1", false, false},
		{"slack", "https://hooks.slack.com/services/x", false, true},
		{"email", "ops@example.com, Dev <dev@example.com>", true, true},
		{"email", "ops@example.com", false, false},
		{"email", "not an address", true, false},
		{"pager", "x", true, false},
	} {
		if err := ValidateTarget(tc.kind, tc.target, tc.smtp); (err == nil) != tc.ok {
			t.Errorf("ValidateTarget(%s, %s) = %v", tc.kind, tc.target, err)
		}
	}
}

// fakeSMTP accepts one message without TLS or auth.
func fakeSMTP(t *testing.T) (port int, msgs chan string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	msgs = make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		say := func(s string) { io.WriteString(conn, s+"\r\n") }
		say("220 fake ESMTP")
		var env strings.Builder
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			cmd := strings.ToUpper(strings.TrimSpace(line))
			switch {
			case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
				say("250 fake")
			case strings.HasPrefix(cmd, "MAIL"), strings.HasPrefix(cmd, "RCPT"):
				env.WriteString(strings.TrimSpace(line) + "\n")
				say("250 ok")
			case cmd == "DATA":
				say("354 go")
				var data strings.Builder
				for {
					l, err := r.ReadString('\n')
					if err != nil || l == ".\r\n" {
						break
					}
					data.WriteString(l)
				}
				msgs <- env.String() + "\n" + data.String()
				say("250 queued")
			case cmd == "QUIT":
				say("221 bye")
				return
			default:
				say("250 ok")
			}
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, msgs
}

func TestEmail(t *testing.T) {
	n, _, _ := newNotifier(t)
	port, msgs := fakeSMTP(t)
	n.SMTP = SMTP{Host: "127.0.0.1", Port: port, From: "Parcel <parcel@example.com>"}
	ch := store.AlertChannel{Name: "ops", Kind: store.ChannelEmail, Target: "ops@example.com, Dev <dev@example.com>"}
	ev := Event{Level: store.LevelCritical, Title: "Disk 91% full\r\nBcc: evil@example.com", Body: "line one\nline two", Link: "/server"}
	if err := n.Send(context.Background(), ch, ev); err != nil {
		t.Fatal(err)
	}
	m := <-msgs
	for _, want := range []string{
		"MAIL FROM:<parcel@example.com>", "RCPT TO:<ops@example.com>", "RCPT TO:<dev@example.com>",
		"Subject: [Parcel] Disk 91% full  Bcc: evil@example.com\r\n",
		"line one\r\nline two\r\n\r\nhttps://parcel.example.com/server\r\n",
	} {
		if !strings.Contains(m, want) {
			t.Errorf("message lacks %q:\n%s", want, m)
		}
	}
	if strings.Contains(m, "\r\nBcc:") {
		t.Errorf("header injection:\n%s", m)
	}
}

type recorder struct{ events []Event }

func (r *recorder) Notify(_ context.Context, ev Event) bool {
	r.events = append(r.events, ev)
	return true
}

func TestDeploysOnlyAlertsProduction(t *testing.T) {
	rec := &recorder{}
	d := Deploys{Alerts: rec}
	p := store.Project{ID: "prj_1", Name: "web"}
	ctx := context.Background()
	d.DeploymentChanged(ctx, p, store.Deployment{Environment: store.EnvPreview, Status: store.StatusFailed})
	d.DeploymentChanged(ctx, p, store.Deployment{Environment: store.EnvProduction, Status: store.StatusBuilding})
	d.DeploymentChanged(ctx, p, store.Deployment{Environment: store.EnvProduction, Status: store.StatusFailed,
		GitSHA: "abcdef1234", Error: "build failed: exit 1"})
	d.DeploymentChanged(ctx, p, store.Deployment{Environment: store.EnvProduction, Status: store.StatusReady})
	if len(rec.events) != 2 {
		t.Fatalf("events = %+v", rec.events)
	}
	if f := rec.events[0]; f.Title != "Production deploy of web failed" || f.Key != "deploy:prj_1" ||
		!strings.HasPrefix(f.Body, "Commit abcdef1: build failed: exit 1") || f.Link != "/projects/web" {
		t.Errorf("failure = %+v", f)
	}
	if r := rec.events[1]; r.Level != store.LevelResolved || r.Key != "deploy:prj_1" {
		t.Errorf("recovery = %+v", r)
	}
}
