// Package config loads parceld settings from environment variables.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// TLS modes for Caddy.
const (
	TLSAcme     = "acme"     // public certificates via Let's Encrypt/ZeroSSL
	TLSInternal = "internal" // Caddy's local CA (LAN-only setups)
	TLSOff      = "off"      // plain HTTP on :80 (behind a tunnel or for testing)
)

// Config is the runtime configuration for parceld.
type Config struct {
	// Listen is the address the API server binds to.
	Listen string
	// DataDir holds the SQLite database, build logs and sources.
	DataDir string
	// MasterKeyFile holds the hex-encoded 32-byte key that encrypts secrets.
	MasterKeyFile string
	// AppsDomain is the base domain apps are served under, e.g. "apps.example.com".
	AppsDomain string
	// APIDomain, if set, exposes the API through Caddy at this host so the
	// CLI can reach it remotely, e.g. "parcel.example.com".
	APIDomain string
	// TLS is one of TLSAcme, TLSInternal or TLSOff.
	TLS string
	// ACMEEmail is passed to the ACME CA for expiry notices (optional).
	ACMEEmail string
	// HTTPPort and HTTPSPort are the ports Caddy listens on.
	HTTPPort  int
	HTTPSPort int
	// CaddyAdmin is the URL of Caddy's admin API.
	CaddyAdmin string
	// DockerHost is the Docker Engine endpoint; empty means the Docker default.
	DockerHost string
	// BuildConcurrency is how many builds may run at once.
	BuildConcurrency int
}

// Defaults returns the configuration used when no overrides are set.
func Defaults() Config {
	return Config{
		Listen:           "127.0.0.1:7070",
		DataDir:          "/var/lib/parcel",
		MasterKeyFile:    "/etc/parcel/master.key",
		AppsDomain:       "localhost",
		TLS:              TLSAcme,
		HTTPPort:         80,
		HTTPSPort:        443,
		CaddyAdmin:       "http://127.0.0.1:2019",
		BuildConcurrency: 1,
	}
}

// Load returns Defaults overridden by PARCEL_* environment variables.
func Load() (Config, error) {
	return load(os.Getenv)
}

func load(getenv func(string) string) (Config, error) {
	c := Defaults()
	set := func(dst *string, key string) {
		if v := getenv(key); v != "" {
			*dst = v
		}
	}
	var err error
	setInt := func(dst *int, key string) {
		v := getenv(key)
		if v == "" || err != nil {
			return
		}
		n, convErr := strconv.Atoi(v)
		if convErr != nil || n <= 0 {
			err = fmt.Errorf("%s must be a positive integer, got %q", key, v)
			return
		}
		*dst = n
	}
	set(&c.Listen, "PARCEL_LISTEN")
	set(&c.DataDir, "PARCEL_DATA_DIR")
	set(&c.MasterKeyFile, "PARCEL_MASTER_KEY_FILE")
	set(&c.AppsDomain, "PARCEL_APPS_DOMAIN")
	set(&c.APIDomain, "PARCEL_API_DOMAIN")
	set(&c.TLS, "PARCEL_TLS")
	set(&c.ACMEEmail, "PARCEL_ACME_EMAIL")
	set(&c.CaddyAdmin, "PARCEL_CADDY_ADMIN")
	set(&c.DockerHost, "PARCEL_DOCKER_HOST")
	setInt(&c.HTTPPort, "PARCEL_HTTP_PORT")
	setInt(&c.HTTPSPort, "PARCEL_HTTPS_PORT")
	setInt(&c.BuildConcurrency, "PARCEL_BUILD_CONCURRENCY")
	if err != nil {
		return Config{}, err
	}

	switch c.TLS {
	case TLSAcme, TLSInternal, TLSOff:
	default:
		return Config{}, fmt.Errorf("PARCEL_TLS must be acme, internal or off, got %q", c.TLS)
	}

	for _, p := range []*string{&c.DataDir, &c.MasterKeyFile} {
		if !filepath.IsAbs(*p) {
			abs, err := filepath.Abs(*p)
			if err != nil {
				return Config{}, fmt.Errorf("resolve path %q: %w", *p, err)
			}
			*p = abs
		}
	}
	return c, nil
}

// DBPath is the location of the SQLite database file.
func (c Config) DBPath() string { return filepath.Join(c.DataDir, "parcel.db") }

// LogDir holds one build log file per deployment.
func (c Config) LogDir() string { return filepath.Join(c.DataDir, "logs") }

// SourceDir holds uploaded source tarballs awaiting build.
func (c Config) SourceDir() string { return filepath.Join(c.DataDir, "sources") }

// BuildDir holds extracted sources while a build runs.
func (c Config) BuildDir() string { return filepath.Join(c.DataDir, "builds") }
