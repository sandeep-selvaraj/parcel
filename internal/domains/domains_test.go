package domains

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeep-selvaraj/parcel/internal/store"
)

type fakeDNS struct {
	cname map[string]string
	ips   map[string][]string
}

func (f fakeDNS) LookupCNAME(_ context.Context, host string) (string, error) {
	if c, ok := f.cname[host]; ok {
		return c + ".", nil
	}
	if _, ok := f.ips[host]; ok {
		return host + ".", nil // no CNAME: resolvers return the name itself
	}
	return "", errors.New("no such host")
}

func (f fakeDNS) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	if c, ok := f.cname[host]; ok {
		host = c
	}
	var out []net.IPAddr
	for _, s := range f.ips[host] {
		out = append(out, net.IPAddr{IP: net.ParseIP(s)})
	}
	if len(out) == 0 {
		return nil, errors.New("no such host")
	}
	return out, nil
}

var dns = fakeDNS{
	cname: map[string]string{
		"www.example.com":  "web.apps.example.net",
		"blog.example.com": "other.apps.example.net",
		"cdn.example.com":  "example.cdn-provider.com",
	},
	ips: map[string][]string{
		"web.apps.example.net":     {"203.0.113.10"},
		"other.apps.example.net":   {"203.0.113.10"},
		"example.cdn-provider.com": {"198.51.100.1"},
		"example.com":              {"203.0.113.10"},
		"wrong.example.com":        {"192.0.2.55"},
		"v6.example.com":           {"2001:db8::10"},
	},
}

func TestCheck(t *testing.T) {
	v := &Verifier{Resolver: dns, AppsDomain: "apps.example.net"}
	project := "web.apps.example.net"
	for host, wantErr := range map[string]string{
		"www.example.com":   "",             // CNAME to the project
		"blog.example.com":  "",             // CNAME under the apps domain
		"example.com":       "",             // apex A record at our IP
		"cdn.example.com":   "198.51.100.1", // CNAME elsewhere
		"wrong.example.com": "not this server",
		"none.example.com":  "no DNS records",
	} {
		err := v.Check(context.Background(), host, project)
		switch {
		case wantErr == "" && err != nil:
			t.Errorf("%s: unexpected error %v", host, err)
		case wantErr != "" && (err == nil || !strings.Contains(err.Error(), wantErr)):
			t.Errorf("%s: err = %v, want containing %q", host, err, wantErr)
		}
	}
}

func TestCheckWithConfiguredPublicIPs(t *testing.T) {
	ips, err := ParseIPs("203.0.113.99, 2001:db8::10")
	if err != nil {
		t.Fatal(err)
	}
	v := &Verifier{Resolver: dns, AppsDomain: "apps.example.net", PublicIPs: ips}
	if err := v.Check(context.Background(), "v6.example.com", "web.apps.example.net"); err != nil {
		t.Fatalf("AAAA match: %v", err)
	}
	// example.com points at .10, which isn't in the configured list.
	if err := v.Check(context.Background(), "example.com", "web.apps.example.net"); err == nil {
		t.Fatal("verified against an IP not in PARCEL_PUBLIC_IPS")
	}
	if _, err := ParseIPs("1.2.3.4,nope"); err == nil {
		t.Fatal("invalid IP accepted")
	}
}

func TestCheckUnresolvableProjectHost(t *testing.T) {
	v := &Verifier{Resolver: dns, AppsDomain: "localhost"}
	err := v.Check(context.Background(), "example.com", "web.localhost")
	if err == nil || !strings.Contains(err.Error(), "PARCEL_PUBLIC_IPS") {
		t.Fatalf("err = %v", err)
	}
}

func TestValidate(t *testing.T) {
	if h, err := Validate("WWW.Example.COM", "apps.example.net", "parcel.example.net"); err != nil || h != "www.example.com" {
		t.Fatalf("Validate = %q, %v", h, err)
	}
	for _, bad := range []string{"web.apps.example.net", "apps.example.net", "parcel.example.net", "localhost", "*.example.com"} {
		if _, err := Validate(bad, "apps.example.net", "parcel.example.net"); err == nil {
			t.Errorf("Validate(%q) accepted", bad)
		}
	}
}

func TestWatcherVerifiesAndSyncs(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p, _ := st.CreateProject(ctx, store.Project{Name: "web"})
	st.AddDomain(ctx, p.ID, "www.example.com")
	st.AddDomain(ctx, p.ID, "wrong.example.com")

	syncs := 0
	w := &Watcher{
		Store:    st,
		Verifier: &Verifier{Resolver: dns, AppsDomain: "apps.example.net"},
		HostFor:  func(n string) string { return n + ".apps.example.net" },
		Sync:     func(context.Context) error { syncs++; return nil },
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	n, err := w.CheckPending(ctx)
	if err != nil || n != 1 || syncs != 1 {
		t.Fatalf("CheckPending = %d, %v; syncs = %d", n, err, syncs)
	}
	ok, _ := st.GetDomain(ctx, "www.example.com")
	bad, _ := st.GetDomain(ctx, "wrong.example.com")
	if !ok.Verified || bad.Verified || !strings.Contains(bad.LastError, "not this server") {
		t.Fatalf("www=%+v wrong=%+v", ok, bad)
	}
	// Nothing new verified: no sync.
	if n, _ := w.CheckPending(ctx); n != 0 || syncs != 1 {
		t.Fatalf("second pass: n=%d syncs=%d", n, syncs)
	}
}
