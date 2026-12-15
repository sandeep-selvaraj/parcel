// Package router configures Caddy, which terminates TLS and proxies each
// hostname to the container serving it.
//
// parceld owns Caddy's whole config: every change regenerates it from the
// database and loads it atomically through the admin API. That keeps
// Caddy and the database from drifting apart and makes Apply idempotent.
package router

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"time"
)

// TLS modes (mirroring config.TLS*).
const (
	TLSAcme     = "acme"
	TLSInternal = "internal"
	TLSOff      = "off"
)

// Route sends requests for Host to Upstream ("127.0.0.1:port").
type Route struct {
	Host     string
	Upstream string
	// Stream disables response buffering (for SSE/streaming APIs).
	Stream bool
}

// Router applies the full set of routes.
type Router interface {
	Apply(ctx context.Context, routes []Route) error
}

// Options control the generated Caddy config.
type Options struct {
	AdminURL  string // e.g. http://127.0.0.1:2019
	TLS       string // TLSAcme, TLSInternal or TLSOff
	ACMEEmail string
	HTTPPort  int
	HTTPSPort int
}

// Caddy is a Router backed by Caddy's admin API.
type Caddy struct {
	opts Options
	http *http.Client
}

var _ Router = (*Caddy)(nil)

// NewCaddy returns a Caddy router.
func NewCaddy(opts Options) *Caddy {
	return &Caddy{opts: opts, http: &http.Client{Timeout: 30 * time.Second}}
}

// Ping checks the admin API is reachable.
func (c *Caddy) Ping(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.opts.AdminURL+"/config/", nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("caddy admin API unreachable: %w", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("caddy admin API returned %d", resp.StatusCode)
	}
	return nil
}

// Apply loads a config containing exactly routes.
func (c *Caddy) Apply(ctx context.Context, routes []Route) error {
	cfg, err := BuildConfig(c.opts, routes)
	if err != nil {
		return err
	}
	body, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.opts.AdminURL+"/load", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("caddy admin API unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		return fmt.Errorf("caddy rejected config (%d): %s", resp.StatusCode, bytes.TrimSpace(msg))
	}
	return nil
}

type obj = map[string]any

// BuildConfig returns the Caddy JSON config for routes. It is pure so it
// can be tested without Caddy.
func BuildConfig(opts Options, routes []Route) (obj, error) {
	admin, err := url.Parse(opts.AdminURL)
	if err != nil || admin.Host == "" {
		return nil, fmt.Errorf("invalid caddy admin URL %q", opts.AdminURL)
	}

	// Sort for a stable config (and stable diffs in tests).
	routes = append([]Route(nil), routes...)
	sort.Slice(routes, func(i, j int) bool { return routes[i].Host < routes[j].Host })

	var caddyRoutes []any
	seen := map[string]bool{}
	for _, r := range routes {
		if seen[r.Host] {
			return nil, fmt.Errorf("duplicate route for host %s", r.Host)
		}
		seen[r.Host] = true
		proxy := obj{
			"handler":   "reverse_proxy",
			"upstreams": []any{obj{"dial": r.Upstream}},
		}
		if r.Stream {
			proxy["flush_interval"] = -1
		}
		caddyRoutes = append(caddyRoutes, obj{
			"match":    []any{obj{"host": []string{r.Host}}},
			"handle":   []any{proxy},
			"terminal": true,
		})
	}
	// Anything else gets a clear 404 instead of Caddy's empty response.
	caddyRoutes = append(caddyRoutes, obj{
		"handle": []any{obj{
			"handler":     "static_response",
			"status_code": 404,
			"headers":     obj{"Content-Type": []string{"text/plain; charset=utf-8"}},
			"body":        "No Parcel deployment is serving this address.\n",
		}},
	})

	server := obj{"routes": caddyRoutes}
	httpApp := obj{
		"http_port":  opts.HTTPPort,
		"https_port": opts.HTTPSPort,
		"servers":    obj{"parcel": server},
	}
	cfg := obj{
		"admin": obj{"listen": admin.Host},
		"apps":  obj{"http": httpApp},
	}

	switch opts.TLS {
	case TLSOff:
		server["listen"] = []string{":" + strconv.Itoa(opts.HTTPPort)}
		server["automatic_https"] = obj{"disable": true}
	case TLSAcme, TLSInternal:
		// Caddy obtains a certificate for every host in the route matchers
		// and adds an HTTP->HTTPS redirect on http_port automatically.
		server["listen"] = []string{":" + strconv.Itoa(opts.HTTPSPort)}
		issuer := obj{"module": "acme"}
		if opts.TLS == TLSInternal {
			issuer = obj{"module": "internal"}
		} else if opts.ACMEEmail != "" {
			issuer["email"] = opts.ACMEEmail
		}
		cfg["apps"].(obj)["tls"] = obj{
			"automation": obj{"policies": []any{obj{"issuers": []any{issuer}}}},
		}
	default:
		return nil, fmt.Errorf("unknown TLS mode %q", opts.TLS)
	}
	return cfg, nil
}
