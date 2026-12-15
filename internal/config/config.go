// Package config loads parceld settings from environment variables.
package config

import (
	"fmt"
	"os"
	"path/filepath"
)

// Config is the runtime configuration for parceld.
type Config struct {
	// Listen is the address the API server binds to.
	Listen string
	// DataDir holds the SQLite database, build logs and static site output.
	DataDir string
	// AppsDomain is the base domain apps are served under, e.g. "apps.example.com".
	AppsDomain string
	// CaddyAdmin is the URL of Caddy's admin API.
	CaddyAdmin string
	// DockerHost is the Docker Engine endpoint; empty means the Docker default.
	DockerHost string
}

// Defaults returns the configuration used when no overrides are set.
func Defaults() Config {
	return Config{
		Listen:     "127.0.0.1:7070",
		DataDir:    "/var/lib/parcel",
		CaddyAdmin: "http://127.0.0.1:2019",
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
	set(&c.Listen, "PARCEL_LISTEN")
	set(&c.DataDir, "PARCEL_DATA_DIR")
	set(&c.AppsDomain, "PARCEL_APPS_DOMAIN")
	set(&c.CaddyAdmin, "PARCEL_CADDY_ADMIN")
	set(&c.DockerHost, "PARCEL_DOCKER_HOST")

	if !filepath.IsAbs(c.DataDir) {
		abs, err := filepath.Abs(c.DataDir)
		if err != nil {
			return Config{}, fmt.Errorf("resolve data dir: %w", err)
		}
		c.DataDir = abs
	}
	return c, nil
}

// DBPath is the location of the SQLite database file.
func (c Config) DBPath() string {
	return filepath.Join(c.DataDir, "parcel.db")
}
