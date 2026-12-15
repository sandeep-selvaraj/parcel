package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/config"
	"github.com/sandeep-selvaraj/parcel/internal/update"
	"github.com/sandeep-selvaraj/parcel/internal/version"
)

// selfUpdate installs the latest (or a given) release over this binary
// and restarts the systemd service. Run it as root:
//
//	sudo parceld update
func selfUpdate(args []string) error {
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	check := fs.Bool("check", false, "only report whether an update is available")
	want := fs.String("version", "", "install this release (e.g. v0.4.0) instead of the latest, also to downgrade")
	noRestart := fs.Bool("no-restart", false, "don't restart the parceld service afterwards")
	fs.Parse(args)

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	c := &update.Client{Repo: cfg.UpdateRepo}

	target := *want
	if target == "" {
		rel, err := c.Latest(ctx)
		if err != nil {
			return fmt.Errorf("find the latest release: %w", err)
		}
		target = rel.Version
		if !update.Newer(version.Version, target) {
			fmt.Printf("parceld %s is up to date (latest release: %s).\n", version.Version, target)
			return nil
		}
		fmt.Printf("parceld %s → %s (notes: %s)\n", version.Version, target, rel.URL)
	}
	if *check {
		return nil
	}

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	// Fail before downloading if we can't write next to the binary.
	probe := exe + ".new"
	if f, err := os.OpenFile(probe, os.O_CREATE|os.O_WRONLY, 0o755); err != nil {
		return fmt.Errorf("can't replace %s (%v); run with sudo", exe, err)
	} else {
		f.Close()
		os.Remove(probe)
	}

	tmp, err := os.MkdirTemp("", "parcel-update-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	fmt.Printf("Downloading %s %s…\n", c.AssetName(), target)
	bin, err := c.Download(ctx, target, tmp)
	if err != nil {
		return err
	}
	out, err := update.Install(ctx, bin, exe)
	if err != nil {
		return err
	}
	fmt.Printf("✓ Installed %s (checksum verified) at %s\n", out, exe)

	if *noRestart {
		fmt.Println("Restart parceld to run the new version: sudo systemctl restart parceld")
		return nil
	}
	if _, err := exec.LookPath("systemctl"); err != nil || exec.Command("systemctl", "is-active", "--quiet", "parceld").Run() != nil {
		fmt.Println("parceld isn't running under systemd here; restart it yourself to run the new version.")
		return nil
	}
	fmt.Println("Restarting parceld (running deployments keep serving)…")
	if out, err := exec.Command("systemctl", "restart", "parceld").CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl restart parceld: %v: %s", err, out)
	}
	if err := waitHealthy(cfg.Listen, 60*time.Second); err != nil {
		return fmt.Errorf("parceld didn't come back healthy: %w; check journalctl -u parceld -n 50, "+
			"and go back with: sudo parceld update --version v%s", err, version.Version)
	}
	fmt.Println("✓ parceld is back up.")
	return nil
}

func waitHealthy(listen string, timeout time.Duration) error {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return err
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	url := "http://" + net.JoinHostPort(host, port) + "/healthz"
	deadline := time.Now().Add(timeout)
	last := errors.New("no answer")
	for time.Now().Before(deadline) {
		resp, err := http.Get(url)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			last = fmt.Errorf("healthz answered %s", resp.Status)
		} else {
			last = err
		}
		time.Sleep(time.Second)
	}
	return last
}
