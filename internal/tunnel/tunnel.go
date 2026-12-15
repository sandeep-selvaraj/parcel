// Package tunnel serves Parcel through a Cloudflare Tunnel, for machines
// behind NAT or without a public IP (a Pi at home).
//
// parceld runs cloudflared as a container on the host network and points
// the tunnel's single catch-all ingress rule at Caddy, which already
// routes by hostname. It then keeps the DNS records for the apps domain
// (a wildcard), the API host and every custom domain pointing at the
// tunnel. Records it creates carry a comment, so it only ever deletes its
// own.
package tunnel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/runtime"
	"github.com/sandeep-selvaraj/parcel/internal/store"
)

// ContainerName is cloudflared's container.
const ContainerName = "parcel-cloudflared"

const labelTunnel = "dev.parcel.tunnel"

// Runtime is the subset of runtime.Runtime the tunnel needs.
type Runtime interface {
	PullImage(ctx context.Context, ref string) error
	RunContainer(ctx context.Context, spec runtime.ContainerSpec) (string, error)
	InspectContainer(ctx context.Context, id string) (runtime.ContainerInfo, error)
	RemoveContainer(ctx context.Context, id string) error
}

// Manager runs the tunnel and its DNS.
type Manager struct {
	CF         *Cloudflare
	Token      Token
	RawToken   string
	RT         Runtime
	Image      string
	Origin     string // where cloudflared sends traffic: Caddy, e.g. http://127.0.0.1:80
	Store      *store.Store
	AppsDomain string
	APIDomain  string
	Log        *slog.Logger

	mu        sync.Mutex
	zones     []Zone
	zonesAt   time.Time
	statusMu  sync.Mutex
	status    Status
	statusAt  time.Time
	syncMu    sync.Mutex // one DNS reconcile at a time
	hostErrMu sync.Mutex
	hostErrs  map[string]string
}

// Status is the tunnel's state for /healthz and the dashboard.
type Status struct {
	TunnelID    string            `json:"tunnel_id"`
	Name        string            `json:"name,omitempty"`
	State       string            `json:"state"` // healthy, degraded, down, inactive, unknown
	Connections int               `json:"connections"`
	Container   string            `json:"container"` // running, missing, ...
	DNSErrors   map[string]string `json:"dns_errors,omitempty"`
	Error       string            `json:"error,omitempty"`
}

func (m *Manager) target() string { return m.Token.TunnelID + ".cfargotunnel.com" }

func (m *Manager) comment() string {
	return "managed by parcel (tunnel " + m.Token.TunnelID[:min(8, len(m.Token.TunnelID))] + ")"
}

// tokenHash labels the container, so a changed token recreates it.
func (m *Manager) tokenHash() string {
	h := sha256.Sum256([]byte(m.RawToken))
	return hex.EncodeToString(h[:6])
}

// Start points the tunnel at Caddy, starts cloudflared and syncs DNS.
// Errors are returned but parceld keeps running: apps stay reachable
// locally, and Run retries.
func (m *Manager) Start(ctx context.Context) error {
	var errs []string
	if err := m.CF.SetCatchAll(ctx, m.Token, m.Origin); err != nil {
		errs = append(errs, "set tunnel ingress: "+err.Error())
	}
	if err := m.EnsureContainer(ctx); err != nil {
		errs = append(errs, "start cloudflared: "+err.Error())
	}
	if err := m.SyncDNS(ctx); err != nil {
		errs = append(errs, "sync DNS: "+err.Error())
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// Run re-syncs DNS and checks the container every interval.
func (m *Manager) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := m.EnsureContainer(ctx); err != nil && ctx.Err() == nil {
			m.Log.Warn("cloudflared", "err", err)
		}
		if err := m.SyncDNS(ctx); err != nil && ctx.Err() == nil {
			m.Log.Warn("tunnel DNS sync", "err", err)
		}
	}
}

// EnsureContainer starts cloudflared unless it's already running with
// the current token.
func (m *Manager) EnsureContainer(ctx context.Context) error {
	info, err := m.RT.InspectContainer(ctx, ContainerName)
	if err == nil && info.Labels[labelTunnel] == m.tokenHash() && (info.Running || info.State == "restarting") {
		return nil
	}
	if err == nil {
		if err := m.RT.RemoveContainer(ctx, ContainerName); err != nil {
			return err
		}
	}
	if err := m.RT.PullImage(ctx, m.Image); err != nil {
		return fmt.Errorf("pull %s: %w", m.Image, err)
	}
	_, err = m.RT.RunContainer(ctx, runtime.ContainerSpec{
		Name:  ContainerName,
		Image: m.Image,
		// The token is passed in the environment, not on the command line
		// where `ps` on the host would show it.
		Env:     []string{"TUNNEL_TOKEN=" + m.RawToken},
		Cmd:     []string{"tunnel", "--no-autoupdate", "run"},
		Labels:  map[string]string{labelTunnel: m.tokenHash()},
		Network: "host", // reach Caddy on 127.0.0.1
	})
	if err == nil {
		m.Log.Info("cloudflared started", "tunnel", m.Token.TunnelID)
	}
	return err
}

// Ping reports whether the tunnel is connected (for /healthz). The
// Cloudflare API is asked at most every 30s.
func (m *Manager) Ping(ctx context.Context) error {
	s := m.Status(ctx)
	if s.Container != "running" {
		return fmt.Errorf("cloudflared container is %s", s.Container)
	}
	if s.State != "healthy" && s.State != "degraded" && s.State != "unknown" {
		return fmt.Errorf("tunnel is %s at Cloudflare", s.State)
	}
	return nil
}

// Status returns the tunnel's state.
func (m *Manager) Status(ctx context.Context) Status {
	m.statusMu.Lock()
	defer m.statusMu.Unlock()
	if time.Since(m.statusAt) < 30*time.Second && m.statusAt.After(time.Time{}) {
		s := m.status
		s.DNSErrors = m.dnsErrors()
		return s
	}
	s := Status{TunnelID: m.Token.TunnelID, State: "unknown", Container: "missing"}
	if info, err := m.RT.InspectContainer(ctx, ContainerName); err == nil {
		s.Container = info.State
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if info, err := m.CF.Tunnel(ctx, m.Token); err != nil {
		s.Error = err.Error()
	} else {
		s.Name, s.State, s.Connections = info.Name, info.Status, len(info.Connections)
	}
	m.status, m.statusAt = s, time.Now()
	s.DNSErrors = m.dnsErrors()
	return s
}

func (m *Manager) dnsErrors() map[string]string {
	m.hostErrMu.Lock()
	defer m.hostErrMu.Unlock()
	if len(m.hostErrs) == 0 {
		return nil
	}
	out := make(map[string]string, len(m.hostErrs))
	for k, v := range m.hostErrs {
		out[k] = v
	}
	return out
}

func (m *Manager) accountZones(ctx context.Context) ([]Zone, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.zones != nil && time.Since(m.zonesAt) < 10*time.Minute {
		return m.zones, nil
	}
	zs, err := m.CF.Zones(ctx, m.Token.AccountTag)
	if err != nil {
		return nil, err
	}
	m.zones, m.zonesAt = zs, time.Now()
	return zs, nil
}

// zoneFor finds the zone a hostname belongs to (the longest match).
func zoneFor(zones []Zone, host string) (Zone, bool) {
	host = strings.TrimPrefix(strings.ToLower(host), "*.")
	var best Zone
	for _, z := range zones {
		n := strings.ToLower(z.Name)
		if (host == n || strings.HasSuffix(host, "."+n)) && len(n) > len(best.Name) {
			best = z
		}
	}
	return best, best.ID != ""
}

// desired lists the hostnames that should point at the tunnel.
func (m *Manager) desired(ctx context.Context) ([]string, error) {
	hosts := []string{"*." + m.AppsDomain}
	if m.APIDomain != "" {
		hosts = append(hosts, m.APIDomain)
	}
	ds, err := m.Store.ListDomains(ctx, "")
	if err != nil {
		return nil, err
	}
	for _, d := range ds {
		hosts = append(hosts, d.Hostname)
	}
	return hosts, nil
}

// SyncDNS creates missing records and deletes Parcel's stale ones.
func (m *Manager) SyncDNS(ctx context.Context) error {
	m.syncMu.Lock()
	defer m.syncMu.Unlock()
	zones, err := m.accountZones(ctx)
	if err != nil {
		return err
	}
	hosts, err := m.desired(ctx)
	if err != nil {
		return err
	}
	want := map[string]bool{}
	errs := map[string]string{}
	for _, h := range hosts {
		want[strings.ToLower(h)] = true
		if err := m.ensureRecord(ctx, zones, h); err != nil {
			errs[h] = err.Error()
		}
	}
	if z, ok := zoneFor(zones, m.AppsDomain); ok && !strings.EqualFold(z.Name, m.AppsDomain) {
		errs["*."+m.AppsDomain] = joinErr(errs["*."+m.AppsDomain], fmt.Sprintf(
			"Cloudflare's free certificate covers %s and *.%s only, not *.%s: HTTPS for apps fails "+
				"unless you buy an Advanced Certificate. Use PARCEL_APPS_DOMAIN=%s, or a subdomain zone",
			z.Name, z.Name, m.AppsDomain, z.Name))
	}
	// Delete our records nobody wants any more (a removed domain).
	var delErr error
	for _, z := range zones {
		rs, err := m.CF.Records(ctx, z.ID, url.Values{"comment.exact": {m.comment()}})
		if err != nil {
			delErr = err
			continue
		}
		for _, r := range rs {
			if !want[strings.ToLower(r.Name)] {
				if err := m.CF.DeleteRecord(ctx, z.ID, r.ID); err != nil {
					delErr = err
					continue
				}
				m.Log.Info("removed tunnel DNS record", "name", r.Name)
			}
		}
	}
	m.hostErrMu.Lock()
	m.hostErrs = errs
	m.hostErrMu.Unlock()
	if len(errs) > 0 {
		names := make([]string, 0, len(errs))
		for h := range errs {
			names = append(names, h)
		}
		sort.Strings(names)
		return fmt.Errorf("%d hostname(s) not routed: %s", len(errs), strings.Join(names, ", "))
	}
	return delErr
}

func joinErr(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}

// ensureRecord makes host a proxied CNAME to the tunnel.
func (m *Manager) ensureRecord(ctx context.Context, zones []Zone, host string) error {
	z, ok := zoneFor(zones, host)
	if !ok {
		return fmt.Errorf("%s isn't in a zone of this Cloudflare account; add the domain to Cloudflare first "+
			"(tunnels only serve domains on Cloudflare)", strings.TrimPrefix(host, "*."))
	}
	rs, err := m.CF.Records(ctx, z.ID, url.Values{"name": {host}})
	if err != nil {
		return err
	}
	for _, r := range rs {
		if r.Type == "CNAME" && strings.EqualFold(r.Content, m.target()) {
			return nil
		}
	}
	if len(rs) > 0 {
		return fmt.Errorf("%s already has a %s record (%s) in Cloudflare; delete it so Parcel can point %s at the tunnel",
			host, rs[0].Type, rs[0].Content, host)
	}
	err = m.CF.CreateRecord(ctx, z.ID, Record{Type: "CNAME", Name: host, Content: m.target(), Proxied: true, Comment: m.comment()})
	if err == nil {
		m.Log.Info("created tunnel DNS record", "name", host)
	}
	return err
}

// Check implements domain verification in tunnel mode: a custom domain is
// verified once its record points at the tunnel (created if needed).
func (m *Manager) Check(ctx context.Context, hostname, _ string) error {
	zones, err := m.accountZones(ctx)
	if err != nil {
		return err
	}
	return m.ensureRecord(ctx, zones, hostname)
}
