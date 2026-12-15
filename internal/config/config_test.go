package config

import (
	"path/filepath"
	"testing"
)

func TestLoadDefaults(t *testing.T) {
	c, err := load(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if c != Defaults() {
		t.Fatalf("got %+v, want defaults %+v", c, Defaults())
	}
}

func TestLoadOverrides(t *testing.T) {
	env := map[string]string{
		"PARCEL_LISTEN":      ":9000",
		"PARCEL_DATA_DIR":    "relative/data",
		"PARCEL_APPS_DOMAIN": "apps.example.com",
	}
	c, err := load(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != ":9000" || c.AppsDomain != "apps.example.com" {
		t.Fatalf("overrides not applied: %+v", c)
	}
	if !filepath.IsAbs(c.DataDir) {
		t.Fatalf("data dir not made absolute: %q", c.DataDir)
	}
	if c.CaddyAdmin != Defaults().CaddyAdmin {
		t.Fatalf("unset key changed: %q", c.CaddyAdmin)
	}
}
