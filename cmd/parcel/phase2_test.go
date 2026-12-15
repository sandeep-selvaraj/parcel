package main

import (
	"flag"
	"testing"
)

func TestPreviewSlug(t *testing.T) {
	for in, want := range map[string]string{
		"feature/Login--Page": "feature-login-page",
		"dependabot/npm_and_yarn/some-very-long-package-name": "dependabot-npm-and-yarn-some-v",
		"main": "main",
	} {
		if got := previewSlug(in); got != want {
			t.Errorf("previewSlug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestProjectFlagsOnlySendsSetFlags(t *testing.T) {
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	pf := projectFlags(fs)
	fs.Parse([]string{"--output-dir", "", "--image", "nginx"})
	b := pf.body(fs)
	if len(b) != 3 || b["output_dir"] != "" || b["build_type"] != "image" {
		t.Fatalf("body = %v", b)
	}
}

func TestFilenameFromDisposition(t *testing.T) {
	if got := filenameFrom(`attachment; filename="main-20261215T082333.sql.gz"`, "x"); got != "main-20261215T082333.sql.gz" {
		t.Fatal(got)
	}
	// Never trust a path from the server.
	if got := filenameFrom(`attachment; filename="../../etc/passwd"`, "fallback"); got != "fallback" {
		t.Fatal(got)
	}
}

func TestSpark(t *testing.T) {
	if got := spark([]float64{0, 1, 2, 3, 4, 5, 6, 7}, 40); got != "▁▂▃▄▅▆▇█" {
		t.Errorf("spark = %q", got)
	}
	if got := spark([]float64{0, 0, 0}, 40); got != "▁▁▁" {
		t.Errorf("flat = %q", got)
	}
	long := make([]float64, 100)
	for i := range long {
		long[i] = float64(i)
	}
	if got := []rune(spark(long, 10)); len(got) != 10 || got[9] != '█' || got[0] != '▁' {
		t.Errorf("bucketed = %q", string(got))
	}
}
