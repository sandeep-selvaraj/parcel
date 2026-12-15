// Package domains verifies that custom domains point at this server before
// Parcel routes (and requests certificates for) them.
//
// A domain is verified when its DNS either CNAMEs to the project's host
// (or anything under the apps domain), or resolves to one of this
// server's public IPs. Routing a hostname only after its DNS points here
// stops one project from claiming a domain it doesn't control, and avoids
// burning Let's Encrypt rate limits on names that can't validate.
package domains

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/store"
)

// Resolver is the subset of net.Resolver used for verification.
type Resolver interface {
	LookupCNAME(ctx context.Context, host string) (string, error)
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// Verifier checks DNS for custom domains.
type Verifier struct {
	Resolver   Resolver
	AppsDomain string
	// PublicIPs are this server's public addresses. If empty, the
	// project's own host is resolved to find them.
	PublicIPs []net.IP
}

// Check returns nil if hostname's DNS points at this server for the
// project served at projectHost, or an error explaining what to fix.
func (v *Verifier) Check(ctx context.Context, hostname, projectHost string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	if cname, err := v.Resolver.LookupCNAME(ctx, hostname); err == nil {
		cname = strings.TrimSuffix(strings.ToLower(cname), ".")
		if cname == projectHost || strings.HasSuffix(cname, "."+v.AppsDomain) {
			return nil
		}
	}

	addrs, err := v.Resolver.LookupIPAddr(ctx, hostname)
	if err != nil || len(addrs) == 0 {
		return fmt.Errorf("%s has no DNS records yet. Add a CNAME record pointing to %s", hostname, projectHost)
	}

	expected := v.PublicIPs
	if len(expected) == 0 {
		own, err := v.Resolver.LookupIPAddr(ctx, projectHost)
		if err != nil || len(own) == 0 {
			return fmt.Errorf("can't determine this server's IP: %s doesn't resolve. "+
				"Set PARCEL_PUBLIC_IPS, or point %s at it with a CNAME", projectHost, hostname)
		}
		for _, a := range own {
			expected = append(expected, a.IP)
		}
	}
	for _, a := range addrs {
		for _, ip := range expected {
			if a.IP.Equal(ip) {
				return nil
			}
		}
	}
	return fmt.Errorf("%s points to %s, not this server (%s). Point it at %s with a CNAME, or at %s with an A/AAAA record",
		hostname, joinIPs(ipAddrs(addrs)), joinIPs(expected), projectHost, joinIPs(expected))
}

func ipAddrs(addrs []net.IPAddr) []net.IP {
	out := make([]net.IP, len(addrs))
	for i, a := range addrs {
		out[i] = a.IP
	}
	return out
}

func joinIPs(ips []net.IP) string {
	s := make([]string, len(ips))
	for i, ip := range ips {
		s[i] = ip.String()
	}
	sort.Strings(s)
	return strings.Join(s, ", ")
}

// ParseIPs parses a comma-separated list of IP addresses.
func ParseIPs(s string) ([]net.IP, error) {
	var out []net.IP
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		ip := net.ParseIP(part)
		if ip == nil {
			return nil, fmt.Errorf("invalid IP address %q", part)
		}
		out = append(out, ip)
	}
	return out, nil
}

// Validate checks that a hostname may be attached as a custom domain: it
// must be a valid name and not collide with Parcel's own hosts.
func Validate(hostname, appsDomain, apiHost string) (string, error) {
	h, err := store.NormalizeHostname(hostname)
	if err != nil {
		return "", err
	}
	if h == appsDomain || strings.HasSuffix(h, "."+appsDomain) {
		return "", fmt.Errorf("%s is under the apps domain %s; those hosts are assigned automatically", h, appsDomain)
	}
	if apiHost != "" && h == apiHost {
		return "", errors.New("that hostname serves the Parcel API")
	}
	return h, nil
}

// Watcher re-checks unverified domains periodically and syncs routes when
// one becomes verified.
// Checker verifies one domain: *Verifier checks public DNS; in tunnel
// mode the tunnel manager creates the Cloudflare record instead.
type Checker interface {
	Check(ctx context.Context, hostname, projectHost string) error
}

type Watcher struct {
	Store    *store.Store
	Verifier Checker
	// HostFor returns a project's production host.
	HostFor func(projectName string) string
	// Sync re-applies routes.
	Sync     func(ctx context.Context) error
	Interval time.Duration
	Log      *slog.Logger
}

// Run checks every Interval until ctx is cancelled.
func (w *Watcher) Run(ctx context.Context) {
	if w.Interval <= 0 {
		w.Interval = 2 * time.Minute
	}
	t := time.NewTicker(w.Interval)
	defer t.Stop()
	for {
		if _, err := w.CheckPending(ctx); err != nil && ctx.Err() == nil {
			w.Log.Warn("domain check failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// CheckPending verifies every unverified domain once, syncing routes if
// any became verified. It returns how many did.
func (w *Watcher) CheckPending(ctx context.Context) (int, error) {
	all, err := w.Store.ListDomains(ctx, "")
	if err != nil {
		return 0, err
	}
	n := 0
	for _, d := range all {
		if d.Verified {
			continue
		}
		ok, err := w.CheckOne(ctx, d)
		if err != nil {
			return n, err
		}
		if ok {
			n++
		}
	}
	if n > 0 {
		return n, w.Sync(ctx)
	}
	return n, nil
}

// CheckOne verifies one domain and records the result. It does not sync.
func (w *Watcher) CheckOne(ctx context.Context, d store.Domain) (bool, error) {
	p, err := w.Store.GetProject(ctx, d.ProjectID)
	if err != nil {
		return false, err
	}
	checkErr := w.Verifier.Check(ctx, d.Hostname, w.HostFor(p.Name))
	msg := ""
	if checkErr != nil {
		msg = checkErr.Error()
	} else {
		w.Log.Info("custom domain verified", "domain", d.Hostname, "project", p.Name)
	}
	return checkErr == nil, w.Store.RecordDomainCheck(ctx, d.Hostname, checkErr == nil, msg)
}
