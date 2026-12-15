package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func archive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func releaseServer(t *testing.T, arc []byte, sum string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/parcel/releases/latest":
			fmt.Fprint(w, `{"tag_name":"v1.2.0","html_url":"https://example.com/notes","published_at":"2026-12-01T00:00:00Z"}`)
		case "/acme/parcel/releases/download/v1.2.0/checksums.txt":
			fmt.Fprintf(w, "%s  parceld_linux_arm64.tar.gz\n0000  parceld_linux_amd64.tar.gz\n", sum)
		case "/acme/parcel/releases/download/v1.2.0/parceld_linux_arm64.tar.gz":
			w.Write(arc)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestLatestDownloadInstall(t *testing.T) {
	script := "#!/bin/sh\necho 'parceld 1.2.0 (abc)'\n"
	arc := archive(t, map[string]string{"parceld": script, "deploy/parceld.env.example": "x"})
	sum := sha256.Sum256(arc)
	srv := releaseServer(t, arc, hex.EncodeToString(sum[:]))
	c := &Client{Repo: "acme/parcel", API: srv.URL, Web: srv.URL, Arch: "arm64"}
	ctx := context.Background()

	rel, err := c.Latest(ctx)
	if err != nil || rel.Version != "v1.2.0" || rel.URL != "https://example.com/notes" {
		t.Fatalf("Latest = %+v, %v", rel, err)
	}
	dir := t.TempDir()
	bin, err := c.Download(ctx, rel.Version, dir)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(bin); string(b) != script {
		t.Fatalf("extracted %q", b)
	}
	target := filepath.Join(t.TempDir(), "parceld")
	os.WriteFile(target, []byte("old"), 0o755)
	out, err := Install(ctx, bin, target)
	if err != nil || out != "parceld 1.2.0 (abc)" {
		t.Fatalf("Install = %q, %v", out, err)
	}
	if b, _ := os.ReadFile(target); string(b) != script {
		t.Fatal("target not replaced")
	}
	if _, err := os.Stat(target + ".new"); !os.IsNotExist(err) {
		t.Fatal("staged file left behind")
	}
}

func TestDownloadRefusesBadChecksum(t *testing.T) {
	arc := archive(t, map[string]string{"parceld": "x"})
	srv := releaseServer(t, arc, strings.Repeat("ab", 32))
	c := &Client{Repo: "acme/parcel", API: srv.URL, Web: srv.URL, Arch: "arm64"}
	dir := t.TempDir()
	if _, err := c.Download(context.Background(), "v1.2.0", dir); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("err = %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("left files: %v", entries)
	}
	c.Arch = "riscv64"
	if _, err := c.Download(context.Background(), "v1.2.0", dir); err == nil || !strings.Contains(err.Error(), "no entry") {
		t.Fatalf("err = %v", err)
	}
}

func TestInstallRefusesBrokenBinary(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "parceld.new")
	os.WriteFile(bad, []byte("not a program"), 0o755)
	target := filepath.Join(dir, "parceld")
	os.WriteFile(target, []byte("old"), 0o755)
	if _, err := Install(context.Background(), bad, target); err == nil {
		t.Fatal("installed a broken binary")
	}
	if b, _ := os.ReadFile(target); string(b) != "old" {
		t.Fatal("target changed")
	}
}

func TestNewer(t *testing.T) {
	for _, tc := range []struct {
		cur, latest string
		want        bool
	}{
		{"0.1.0", "v0.2.0", true},
		{"v0.2.0", "v0.2.0", false},
		{"0.10.0", "v0.9.9", false},
		{"1.0.0-rc1", "v1.0.0", false}, // same core version
		{"dev", "v9.9.9", false},
		{"0.1.0", "garbage", false},
	} {
		if got := Newer(tc.cur, tc.latest); got != tc.want {
			t.Errorf("Newer(%s, %s) = %v", tc.cur, tc.latest, got)
		}
	}
}

func TestChecker(t *testing.T) {
	srv := releaseServer(t, nil, "")
	c := &Checker{Client: &Client{Repo: "acme/parcel", API: srv.URL}, Current: "1.1.0"}
	s := c.Check(context.Background())
	if !s.Available || s.Latest.Version != "v1.2.0" || s.Error != "" {
		t.Fatalf("status = %+v", s)
	}
	c.Client.Repo = "acme/none"
	if s := c.Check(context.Background()); s.Error == "" || !s.Available {
		t.Fatalf("failed check should keep the last result: %+v", s)
	}
	off := &Checker{Disabled: true, Current: "1.0.0"}
	if s := off.Check(context.Background()); !s.Disabled || s.Latest != nil {
		t.Fatalf("disabled = %+v", s)
	}
}
