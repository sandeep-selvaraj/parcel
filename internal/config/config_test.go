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
		"PARCEL_LISTEN":            ":9000",
		"PARCEL_DATA_DIR":          "relative/data",
		"PARCEL_APPS_DOMAIN":       "apps.example.com",
		"PARCEL_TLS":               "off",
		"PARCEL_HTTP_PORT":         "8080",
		"PARCEL_BUILD_CONCURRENCY": "2",
	}
	c, err := load(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != ":9000" || c.AppsDomain != "apps.example.com" || c.TLS != TLSOff {
		t.Fatalf("overrides not applied: %+v", c)
	}
	if c.HTTPPort != 8080 || c.BuildConcurrency != 2 {
		t.Fatalf("int overrides not applied: %+v", c)
	}
	if !filepath.IsAbs(c.DataDir) {
		t.Fatalf("data dir not made absolute: %q", c.DataDir)
	}
	if c.CaddyAdmin != Defaults().CaddyAdmin {
		t.Fatalf("unset key changed: %q", c.CaddyAdmin)
	}
}

func TestLoadRejectsBadValues(t *testing.T) {
	for _, env := range []map[string]string{
		{"PARCEL_TLS": "maybe"},
		{"PARCEL_HTTP_PORT": "eighty"},
		{"PARCEL_BUILD_CONCURRENCY": "0"},
	} {
		if _, err := load(func(k string) string { return env[k] }); err == nil {
			t.Errorf("load(%v) succeeded, want error", env)
		}
	}
}

func TestPhase2Settings(t *testing.T) {
	env := map[string]string{
		"PARCEL_API_DOMAIN": "parcel.test", "PARCEL_TLS": "off", "PARCEL_HTTP_PORT": "8080",
		"PARCEL_GITHUB_APP_ID": "12", "PARCEL_GITHUB_PRIVATE_KEY_FILE": "/k.pem", "PARCEL_GITHUB_WEBHOOK_SECRET": "s",
		"PARCEL_STATIC_DIR": "static",
	}
	c, err := load(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if c.DashboardURL != "http://parcel.test:8080" || !c.GitHubEnabled() || c.KeepDeployments != 5 || c.StaticDir[0] != '/' {
		t.Fatalf("config = %+v", c)
	}
	delete(env, "PARCEL_GITHUB_WEBHOOK_SECRET")
	if c, _ := load(func(k string) string { return env[k] }); c.GitHubEnabled() {
		t.Fatal("GitHub enabled without a webhook secret")
	}
}

func TestTunnelConfig(t *testing.T) {
	base := map[string]string{
		"PARCEL_TUNNEL_TOKEN": "tok", "PARCEL_CLOUDFLARE_API_TOKEN": "cf",
		"PARCEL_APPS_DOMAIN": "example.com", "PARCEL_API_DOMAIN": "parcel.example.com",
	}
	with := func(extra map[string]string) (Config, error) {
		env := map[string]string{}
		for k, v := range base {
			env[k] = v
		}
		for k, v := range extra {
			env[k] = v
		}
		return load(func(k string) string { return env[k] })
	}
	c, err := with(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !c.TunnelEnabled() || c.TLS != TLSOff || c.DashboardURL != "https://parcel.example.com" {
		t.Fatalf("config = %+v", c)
	}
	if s, p := c.PublicScheme(); s != "https" || p != 443 {
		t.Fatalf("public = %s %d", s, p)
	}
	for _, bad := range []map[string]string{
		{"PARCEL_TLS": "acme"},
		{"PARCEL_CLOUDFLARE_API_TOKEN": ""},
		{"PARCEL_APPS_DOMAIN": "localhost"},
		{"PARCEL_UPDATE_CHECK": "maybe"},
		{"PARCEL_ALERT_DISK_PERCENT": "100"},
	} {
		if _, err := with(bad); err == nil {
			t.Errorf("%v: no error", bad)
		}
	}
	if c, _ := with(map[string]string{"PARCEL_UPDATE_CHECK": "off"}); c.UpdateCheck {
		t.Error("update check not disabled")
	}
}
