// Command parceld is the Parcel daemon: API, builder, deployer and router.
//
//	parceld                         run the daemon
//	parceld token create [flags]    issue an API token for the CLI
//	parceld update                  install the latest release (as root)
//	parceld version                 print the version
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/sandeep-selvaraj/parcel/internal/alerts"
	"github.com/sandeep-selvaraj/parcel/internal/monitor"
	"github.com/sandeep-selvaraj/parcel/internal/tunnel"
	"github.com/sandeep-selvaraj/parcel/internal/update"
	"github.com/sandeep-selvaraj/parcel/internal/upkeep"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/api"
	"github.com/sandeep-selvaraj/parcel/internal/builder"
	"github.com/sandeep-selvaraj/parcel/internal/config"
	"github.com/sandeep-selvaraj/parcel/internal/deployer"
	"github.com/sandeep-selvaraj/parcel/internal/domains"
	"github.com/sandeep-selvaraj/parcel/internal/gitclone"
	"github.com/sandeep-selvaraj/parcel/internal/github"
	"github.com/sandeep-selvaraj/parcel/internal/logstream"
	"github.com/sandeep-selvaraj/parcel/internal/router"
	"github.com/sandeep-selvaraj/parcel/internal/runtime"
	"github.com/sandeep-selvaraj/parcel/internal/s3"
	"github.com/sandeep-selvaraj/parcel/internal/secrets"
	"github.com/sandeep-selvaraj/parcel/internal/services"
	"github.com/sandeep-selvaraj/parcel/internal/store"
	"github.com/sandeep-selvaraj/parcel/internal/version"
	"github.com/sandeep-selvaraj/parcel/internal/web"
)

// appNetwork is the bridge network app and service containers share.
const appNetwork = "parcel"

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: logLevel()}))
	var err error
	switch {
	case len(os.Args) > 1 && (os.Args[1] == "version" || os.Args[1] == "--version"):
		fmt.Printf("parceld %s (%s)\n", version.Version, version.Commit)
		return
	case len(os.Args) > 2 && os.Args[1] == "token" && os.Args[2] == "create":
		err = tokenCreate(os.Args[3:])
	case len(os.Args) > 1 && os.Args[1] == "update":
		err = selfUpdate(os.Args[2:])
	case len(os.Args) > 1:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\nusage:\n  parceld\n  parceld token create --email you@example.com [--name laptop]\n  parceld update [--check] [--version vX.Y.Z] [--no-restart]\n  parceld version\n", os.Args[1])
		os.Exit(2)
	default:
		err = run(log)
	}
	if err != nil {
		log.Error("parceld exited", "err", err)
		os.Exit(1)
	}
}

func logLevel() slog.Level {
	if os.Getenv("PARCEL_DEBUG") != "" {
		return slog.LevelDebug
	}
	return slog.LevelInfo
}

// tokenCreate issues an API token, creating the user as owner if needed.
// Run it on the server, as the parcel user:
//
//	sudo -u parcel parceld token create --email you@example.com
func tokenCreate(args []string) error {
	fs := flag.NewFlagSet("token create", flag.ExitOnError)
	email := fs.String("email", "", "account email (created as owner if new)")
	name := fs.String("name", "cli", "label for the token, e.g. the machine using it")
	fs.Parse(args)
	if *email == "" {
		return errors.New("--email is required")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx := context.Background()
	st, err := store.Open(ctx, cfg.DBPath())
	if err != nil {
		return err
	}
	defer st.Close()
	u, err := st.EnsureUser(ctx, *email, "owner")
	if err != nil {
		return err
	}
	tok, err := st.CreateAPIToken(ctx, u.ID, *name)
	if err != nil {
		return err
	}
	_ = st.AddAudit(ctx, store.AuditEntry{
		ActorID: u.ID, Actor: "server shell", Action: "token.create",
		Target: "user=" + u.Email + " name=" + *name,
	})
	fmt.Fprintf(os.Stderr, "Created token %q for %s. It won't be shown again:\n", *name, u.Email)
	fmt.Println(tok)
	return nil
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	for _, dir := range []string{cfg.DataDir, cfg.LogDir(), cfg.SourceDir(), cfg.BuildDir(), cfg.BackupDir()} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("create %s: %w", dir, err)
		}
	}
	// Caddy reads static sites from here, so it's world-readable.
	if err := os.MkdirAll(cfg.StaticDir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", cfg.StaticDir, err)
	}
	publicIPs, err := domains.ParseIPs(cfg.PublicIPs)
	if err != nil {
		return fmt.Errorf("PARCEL_PUBLIC_IPS: %w", err)
	}
	// Builds interrupted by a crash leave scratch directories behind.
	if entries, err := os.ReadDir(cfg.BuildDir()); err == nil {
		for _, e := range entries {
			os.RemoveAll(filepath.Join(cfg.BuildDir(), e.Name()))
		}
	}

	box, err := secrets.LoadKeyFile(cfg.MasterKeyFile)
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, cfg.DBPath())
	if err != nil {
		return err
	}
	defer st.Close()
	schema, _ := st.SchemaVersion(ctx)

	docker, err := runtime.NewDocker(cfg.DockerHost)
	if err != nil {
		return err
	}
	// Docker may still be starting at boot; keep running and let /healthz
	// report it rather than crash-looping under systemd.
	if err := docker.EnsureNetwork(ctx, appNetwork); err != nil {
		log.Warn("docker not ready; app deploys will fail until it is", "err", err)
	}

	logs, err := logstream.New(cfg.LogDir())
	if err != nil {
		return err
	}
	caddy := router.NewCaddy(router.Options{
		AdminURL: cfg.CaddyAdmin, TLS: cfg.TLS, ACMEEmail: cfg.ACMEEmail,
		HTTPPort: cfg.HTTPPort, HTTPSPort: cfg.HTTPSPort,
	})

	scheme, urlPort := cfg.PublicScheme()
	apiUpstream := cfg.Listen
	if host, port, err := net.SplitHostPort(cfg.Listen); err == nil && (host == "" || host == "0.0.0.0") {
		apiUpstream = net.JoinHostPort("127.0.0.1", port)
	}
	dep := deployer.New(deployer.Options{
		SourceDir: cfg.SourceDir(), BuildDir: cfg.BuildDir(), Network: appNetwork,
		AppsDomain: cfg.AppsDomain, URLScheme: scheme, URLPort: urlPort,
		APIHost: cfg.APIDomain, APIUpstream: apiUpstream,
		Concurrency: cfg.BuildConcurrency, StaticDir: cfg.StaticDir, KeepArtifacts: cfg.KeepDeployments,
	}, st, box, docker, &builder.Docker{DockerHost: cfg.DockerHost}, caddy, logs, log)
	dep.Cloner = &gitclone.Cloner{}

	notifier := &alerts.Notifier{
		Store: st, Box: box, DashboardURL: cfg.DashboardURL, Log: log,
		SMTP: alerts.SMTP{
			Host: cfg.SMTPHost, Port: cfg.SMTPPort, Username: cfg.SMTPUsername,
			Password: cfg.SMTPPassword, From: cfg.SMTPFrom,
		},
	}
	notifiers := deployer.Notifiers{alerts.Deploys{Alerts: notifier}}

	var webhook http.Handler
	if cfg.GitHubEnabled() {
		key, err := github.LoadPrivateKey(cfg.GitHubPrivateKeyFile)
		if err != nil {
			return err
		}
		gh := &github.Integration{
			Client:       github.NewClient(int64(cfg.GitHubAppID), key, cfg.GitHubAPI),
			DashboardURL: cfg.DashboardURL, Log: log,
		}
		dep.Fetcher = gh
		notifiers = append(notifiers, gh)
		webhook = &github.WebhookHandler{Secret: cfg.GitHubWebhookSecret, Store: st, Deployer: dep, Log: log}
		if cfg.APIDomain == "" {
			log.Warn("GitHub App configured but PARCEL_API_DOMAIN is empty, so GitHub can't reach the webhook")
		}
		log.Info("GitHub App enabled", "app_id", cfg.GitHubAppID)
	}

	dep.Notifier = notifiers

	svcs := &services.Manager{
		Store: st, Box: box, RT: docker, Network: appNetwork, BackupDir: cfg.BackupDir(), Log: log,
		Alerts: notifier,
	}
	if cfg.S3Enabled() {
		remote := &s3.Client{
			Endpoint: cfg.S3Endpoint, Region: cfg.S3Region, Bucket: cfg.S3Bucket,
			AccessKey: cfg.S3AccessKey, SecretKey: cfg.S3SecretKey, PathStyle: cfg.S3PathStyle,
		}
		svcs.Remote, svcs.RemotePrefix = remote, cfg.S3Prefix
		checkCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		if err := remote.Check(checkCtx, cfg.S3Prefix); err != nil {
			log.Warn("offsite backup storage check failed; backups stay local until it works", "err", err)
		} else {
			log.Info("offsite backups enabled", "endpoint", cfg.S3Endpoint, "bucket", cfg.S3Bucket)
		}
		cancel()
	}
	dep.LinkedEnv = svcs.LinkedEnv
	if err := svcs.Reconcile(ctx); err != nil {
		log.Error("reconcile services", "err", err)
	}

	checks := map[string]api.Pinger{"database": st, "docker": docker, "caddy": caddy}
	var tun *tunnel.Manager
	if cfg.TunnelEnabled() {
		tok, err := tunnel.ParseToken(cfg.TunnelToken)
		if err != nil {
			return fmt.Errorf("PARCEL_TUNNEL_TOKEN: %w", err)
		}
		tun = &tunnel.Manager{
			CF:    &tunnel.Cloudflare{API: cfg.CloudflareAPI, Token: cfg.CloudflareAPIToken},
			Token: tok, RawToken: cfg.TunnelToken, RT: docker, Image: cfg.TunnelImage,
			Origin: "http://127.0.0.1:" + strconv.Itoa(cfg.HTTPPort), Store: st,
			AppsDomain: cfg.AppsDomain, APIDomain: cfg.APIDomain, Log: log,
		}
		checks["tunnel"] = tun
	}

	watcher := &domains.Watcher{
		Store: st,
		Verifier: domains.Checker(&domains.Verifier{
			Resolver: net.DefaultResolver, AppsDomain: cfg.AppsDomain, PublicIPs: publicIPs,
		}),
		HostFor:  func(name string) string { return dep.Host(name, "") },
		Sync:     dep.Sync,
		Interval: 2 * time.Minute,
		Log:      log,
	}

	if tun != nil {
		// In tunnel mode a domain is "verified" once its Cloudflare record
		// points at the tunnel.
		watcher.Verifier = tun
	}

	sampleEvery := time.Duration(cfg.MetricsInterval) * time.Second
	mon := &monitor.Monitor{
		Store: st, RT: docker, Alerts: notifier, DataDir: cfg.DataDir,
		DiskAlertPercent: float64(cfg.AlertDiskPercent), Hostname: monitor.Hostname(), Log: log,
	}
	janitor := &upkeep.Janitor{
		Store: st, Docker: docker, LogDir: cfg.LogDir(), SourceDir: cfg.SourceDir(), Log: log,
	}
	updates := &update.Checker{
		Client:  &update.Client{Repo: cfg.UpdateRepo},
		Current: version.Version,
		// Dev builds can't be compared with releases.
		Disabled: !cfg.UpdateCheck || version.Version == "dev",
	}

	workerCtx, stopWorkers := context.WithCancel(context.Background())
	defer stopWorkers()
	if err := dep.Start(workerCtx); err != nil {
		return err
	}
	go watcher.Run(workerCtx)
	go svcs.RunScheduler(workerCtx, time.Minute)
	go mon.Run(workerCtx, sampleEvery)
	go janitor.Loop(workerCtx, 10*time.Minute, 24*time.Hour)
	go updates.Loop(workerCtx, 5*time.Minute, 24*time.Hour)
	if tun != nil {
		go func() {
			if err := tun.Start(workerCtx); err != nil {
				log.Warn("tunnel setup incomplete; retrying every 2 minutes", "err", err)
			} else {
				log.Info("Cloudflare Tunnel ready", "tunnel", tun.Token.TunnelID)
			}
			tun.Run(workerCtx, 2*time.Minute)
		}()
	}

	ipStrings := make([]string, len(publicIPs))
	for i, ip := range publicIPs {
		ipStrings[i] = ip.String()
	}

	srv := &http.Server{
		Addr: cfg.Listen,
		Handler: api.New(api.Deps{
			Checks: checks,
			Store:  st, Box: box, Deployer: dep, Logs: logs, Runtime: docker,
			Domains: watcher, PublicIPs: ipStrings, GitHubWebhook: webhook, UI: web.Handler(),
			Services: svcs,
			Tunnel:   tunnelStatus(tun),
			Ops: &api.Ops{
				Alerts: notifier, SMTPEnabled: notifier.SMTP.Enabled(), Janitor: janitor, Updates: updates,
				HostInfo: docker.Info, SampleInterval: sampleEvery,
			},
			SourceDir: cfg.SourceDir(), Log: log,
		}).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("parceld listening",
			"addr", cfg.Listen, "data_dir", cfg.DataDir, "apps_domain", cfg.AppsDomain,
			"tls", cfg.TLS, "version", version.Version, "schema", schema)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	err = srv.Shutdown(shutdownCtx)
	// In-flight builds are cancelled; they're marked failed on next start.
	stopWorkers()
	dep.Wait()
	svcs.Wait()
	notifier.Wait()
	return err
}

// tunnelStatus avoids a typed-nil interface when the tunnel is off.
func tunnelStatus(t *tunnel.Manager) api.TunnelStatus {
	if t == nil {
		return nil
	}
	return t
}
