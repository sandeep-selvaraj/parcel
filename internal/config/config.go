// Package config loads parceld settings from environment variables.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	// StaticDir holds built static sites. Caddy serves files from it, so
	// it must be readable by the Caddy user (unlike DataDir).
	StaticDir string
	// KeepDeployments is how many superseded deployments per project keep
	// their image or files for instant rollback.
	KeepDeployments int
	// PublicIPs lists this server's public addresses, comma separated. A
	// custom domain verifies if it has an A/AAAA record pointing at one.
	PublicIPs string
	// DashboardURL is where the dashboard is reachable, used for links in
	// GitHub statuses. Defaults to https://<APIDomain>.
	DashboardURL string

	// GitHub App integration (all three required to enable it).
	GitHubAppID          int
	GitHubPrivateKeyFile string
	GitHubWebhookSecret  string
	// GitHubAPI is the REST API base URL (for GitHub Enterprise Server).
	GitHubAPI string

	// Offsite copies of database backups in S3-compatible storage
	// (enabled when endpoint, bucket and both keys are set).
	S3Endpoint  string
	S3Region    string
	S3Bucket    string
	S3AccessKey string
	S3SecretKey string
	S3Prefix    string
	S3PathStyle bool

	// Email for alerts (optional; webhook, Discord and Slack need none).
	SMTPHost     string
	SMTPPort     int
	SMTPUsername string
	SMTPPassword string
	SMTPFrom     string
	// AlertDiskPercent alerts when the data disk is fuller than this.
	AlertDiskPercent int
	// MetricsInterval is seconds between resource samples.
	MetricsInterval int

	// UpdateRepo publishes releases; UpdateCheck looks for new ones daily.
	UpdateRepo  string
	UpdateCheck bool

	// Cloudflare Tunnel (for hosts without a public IP). TunnelToken is
	// the token of a remotely-managed tunnel; CloudflareAPIToken lets
	// Parcel set its ingress and DNS records.
	TunnelToken        string
	CloudflareAPIToken string
	CloudflareAPI      string // API base URL (tests)
	TunnelImage        string
}

// TunnelEnabled reports whether apps are served through Cloudflare Tunnel.
func (c Config) TunnelEnabled() bool { return c.TunnelToken != "" }

// PublicScheme and PublicPort are how browsers reach apps: through the
// tunnel that's always HTTPS on 443, even though Caddy serves plain HTTP.
func (c Config) PublicScheme() (string, int) {
	switch {
	case c.TunnelEnabled():
		return "https", 443
	case c.TLS == TLSOff:
		return "http", c.HTTPPort
	}
	return "https", c.HTTPSPort
}

// S3Enabled reports whether offsite backups are configured.
func (c Config) S3Enabled() bool {
	return c.S3Endpoint != "" && c.S3Bucket != "" && c.S3AccessKey != "" && c.S3SecretKey != ""
}

// GitHubEnabled reports whether the GitHub App is configured.
func (c Config) GitHubEnabled() bool {
	return c.GitHubAppID != 0 && c.GitHubPrivateKeyFile != "" && c.GitHubWebhookSecret != ""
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
		StaticDir:        "/var/lib/parcel-static",
		KeepDeployments:  5,
		S3Region:         "us-east-1",
		S3Prefix:         "parcel",
		S3PathStyle:      true,
		SMTPPort:         587,
		AlertDiskPercent: 85,
		MetricsInterval:  60,
		UpdateRepo:       "sandeep-selvaraj/parcel",
		UpdateCheck:      true,
		CloudflareAPI:    "https://api.cloudflare.com/client/v4",
		TunnelImage:      "cloudflare/cloudflared:latest",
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
	set(&c.StaticDir, "PARCEL_STATIC_DIR")
	setInt(&c.KeepDeployments, "PARCEL_KEEP_DEPLOYMENTS")
	set(&c.PublicIPs, "PARCEL_PUBLIC_IPS")
	set(&c.DashboardURL, "PARCEL_DASHBOARD_URL")
	setInt(&c.GitHubAppID, "PARCEL_GITHUB_APP_ID")
	set(&c.GitHubPrivateKeyFile, "PARCEL_GITHUB_PRIVATE_KEY_FILE")
	set(&c.GitHubWebhookSecret, "PARCEL_GITHUB_WEBHOOK_SECRET")
	set(&c.GitHubAPI, "PARCEL_GITHUB_API")
	set(&c.S3Endpoint, "PARCEL_BACKUP_S3_ENDPOINT")
	set(&c.S3Region, "PARCEL_BACKUP_S3_REGION")
	set(&c.S3Bucket, "PARCEL_BACKUP_S3_BUCKET")
	set(&c.S3AccessKey, "PARCEL_BACKUP_S3_ACCESS_KEY_ID")
	set(&c.S3SecretKey, "PARCEL_BACKUP_S3_SECRET_ACCESS_KEY")
	set(&c.S3Prefix, "PARCEL_BACKUP_S3_PREFIX")
	set(&c.SMTPHost, "PARCEL_SMTP_HOST")
	setInt(&c.SMTPPort, "PARCEL_SMTP_PORT")
	set(&c.SMTPUsername, "PARCEL_SMTP_USERNAME")
	set(&c.SMTPPassword, "PARCEL_SMTP_PASSWORD")
	set(&c.SMTPFrom, "PARCEL_SMTP_FROM")
	setInt(&c.AlertDiskPercent, "PARCEL_ALERT_DISK_PERCENT")
	setInt(&c.MetricsInterval, "PARCEL_METRICS_INTERVAL")
	set(&c.UpdateRepo, "PARCEL_UPDATE_REPO")
	set(&c.TunnelToken, "PARCEL_TUNNEL_TOKEN")
	set(&c.CloudflareAPIToken, "PARCEL_CLOUDFLARE_API_TOKEN")
	set(&c.CloudflareAPI, "PARCEL_CLOUDFLARE_API")
	set(&c.TunnelImage, "PARCEL_TUNNEL_IMAGE")
	switch v := strings.ToLower(getenv("PARCEL_UPDATE_CHECK")); v {
	case "":
	case "1", "true", "on":
		c.UpdateCheck = true
	case "0", "false", "off":
		c.UpdateCheck = false
	default:
		return Config{}, fmt.Errorf("PARCEL_UPDATE_CHECK must be on or off, got %q", v)
	}
	switch v := getenv("PARCEL_BACKUP_S3_PATH_STYLE"); v {
	case "":
	case "1", "true":
		c.S3PathStyle = true
	case "0", "false":
		c.S3PathStyle = false
	default:
		return Config{}, fmt.Errorf("PARCEL_BACKUP_S3_PATH_STYLE must be true or false, got %q", v)
	}
	if err != nil {
		return Config{}, err
	}
	if c.AlertDiskPercent > 99 {
		return Config{}, fmt.Errorf("PARCEL_ALERT_DISK_PERCENT must be 1-99, got %d", c.AlertDiskPercent)
	}

	switch c.TLS {
	case TLSAcme, TLSInternal, TLSOff:
	default:
		return Config{}, fmt.Errorf("PARCEL_TLS must be acme, internal or off, got %q", c.TLS)
	}

	for _, sf := range []struct {
		dst *string
		env string
	}{
		{&c.GitHubWebhookSecret, "PARCEL_GITHUB_WEBHOOK_SECRET_FILE"},
		{&c.S3SecretKey, "PARCEL_BACKUP_S3_SECRET_ACCESS_KEY_FILE"},
		{&c.SMTPPassword, "PARCEL_SMTP_PASSWORD_FILE"},
		{&c.TunnelToken, "PARCEL_TUNNEL_TOKEN_FILE"},
		{&c.CloudflareAPIToken, "PARCEL_CLOUDFLARE_API_TOKEN_FILE"},
	} {
		if v := getenv(sf.env); v != "" && *sf.dst == "" {
			b, rerr := os.ReadFile(v)
			if rerr != nil {
				return Config{}, fmt.Errorf("read %s: %w", sf.env, rerr)
			}
			*sf.dst = strings.TrimSpace(string(b))
		}
	}

	if c.TunnelEnabled() {
		// Cloudflare terminates TLS; Caddy serves plain HTTP to the tunnel.
		if t := getenv("PARCEL_TLS"); t != "" && t != TLSOff {
			return Config{}, fmt.Errorf("PARCEL_TLS=%s can't be used with a tunnel: Cloudflare provides HTTPS, so leave PARCEL_TLS unset or off", t)
		}
		c.TLS = TLSOff
		if c.CloudflareAPIToken == "" {
			return Config{}, fmt.Errorf("PARCEL_TUNNEL_TOKEN needs PARCEL_CLOUDFLARE_API_TOKEN too, so Parcel can route the tunnel and create DNS records")
		}
		if c.AppsDomain == "localhost" || !strings.Contains(c.AppsDomain, ".") {
			return Config{}, fmt.Errorf("a tunnel needs PARCEL_APPS_DOMAIN set to a domain in your Cloudflare account")
		}
	}

	if c.DashboardURL == "" && c.APIDomain != "" {
		scheme, port := c.PublicScheme()
		c.DashboardURL = scheme + "://" + c.APIDomain
		if (scheme == "https" && port != 443) || (scheme == "http" && port != 80) {
			c.DashboardURL += ":" + strconv.Itoa(port)
		}
	}

	for _, p := range []*string{&c.DataDir, &c.MasterKeyFile, &c.StaticDir} {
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

// BackupDir holds database backups, one directory per service.
func (c Config) BackupDir() string { return filepath.Join(c.DataDir, "backups") }

// BuildDir holds extracted sources while a build runs.
func (c Config) BuildDir() string { return filepath.Join(c.DataDir, "builds") }
