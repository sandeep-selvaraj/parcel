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
