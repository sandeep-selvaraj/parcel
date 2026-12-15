package gitclone

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidURL(t *testing.T) {
	good := map[string]string{
		"https://github.com/owner/repo":        "https://github.com/owner/repo",
		" https://gitlab.com/a/b.git ":         "https://gitlab.com/a/b.git",
		"http://127.0.0.1:3000/me/app.git":     "http://127.0.0.1:3000/me/app.git",
		"https://codeberg.org/group/sub/x.git": "https://codeberg.org/group/sub/x.git",
	}
	for in, want := range good {
		got, err := ValidURL(in)
		if err != nil || got != want {
			t.Errorf("ValidURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{
		"", "github.com/owner/repo", "git@github.com:owner/repo.git", "ssh://git@github.com/o/r",
		"file:///etc", "ext::sh -c id", "https://user:tok@github.com/o/r", "https://github.com/o/r?x=1",
		"https:///nohost", "https://github.com/o/r#frag",
	} {
		if _, err := ValidURL(bad); err == nil {
			t.Errorf("ValidURL(%q) accepted", bad)
		}
	}
	for _, r := range []string{"main", "release/1.2", "v1.0.0"} {
		if !ValidRef(r) {
			t.Errorf("ValidRef(%q) = false", r)
		}
	}
	for _, r := range []string{"", "-x", "a..b", "a b", "--upload-pack=x"} {
		if ValidRef(r) {
			t.Errorf("ValidRef(%q) = true", r)
		}
	}
}

// repo makes a bare repository with a main and a feature branch.
func repo(t *testing.T) (root, mainSHA string) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	root = t.TempDir()
	work := filepath.Join(root, "work")
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(git, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	os.MkdirAll(filepath.Join(work, "web"), 0o755)
	run(root, "init", "-q", "-b", "main", work)
	os.WriteFile(filepath.Join(work, "Dockerfile"), []byte("FROM scratch\n"), 0o644)
	os.WriteFile(filepath.Join(work, "web", "index.html"), []byte("v1"), 0o644)
	run(work, "add", ".")
	run(work, "commit", "-q", "-m", "one")
	mainSHA = run(work, "rev-parse", "HEAD")
	run(work, "checkout", "-q", "-b", "feature")
	os.WriteFile(filepath.Join(work, "web", "index.html"), []byte("feature"), 0o644)
	run(work, "commit", "-q", "-am", "two")
	run(root, "clone", "-q", "--bare", work, filepath.Join(root, "app.git"))
	run(filepath.Join(root, "app.git"), "update-server-info")
	return root, mainSHA
}

// files lists the tarball's entries and returns one file's contents.
func files(t *testing.T, path, want string) ([]string, string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	var names []string
	var body string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue // git archive, like GitHub, adds one; the builder skips it
		}
		names = append(names, h.Name)
		if h.Name == want {
			b, _ := io.ReadAll(tr)
			body = string(b)
		}
	}
	return names, body
}

func TestCloneSmartAndDumbHTTP(t *testing.T) {
	root, mainSHA := repo(t)
	git, _ := exec.LookPath("git")
	smart := httptest.NewServer(&cgi.Handler{
		Path: git, Args: []string{"http-backend"},
		Env:    []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"},
		Stderr: io.Discard,
	})
	defer smart.Close()
	dumb := httptest.NewServer(http.FileServer(http.Dir(root)))
	defer dumb.Close()

	c := &Cloner{}
	for name, base := range map[string]string{"smart": smart.URL, "dumb": dumb.URL} {
		t.Run(name, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "src.tar.gz")
			sha, err := c.Clone(context.Background(), base+"/app.git", "main", dst)
			if err != nil {
				t.Fatal(err)
			}
			if sha != mainSHA {
				t.Errorf("sha = %s, want %s", sha, mainSHA)
			}
			names, body := files(t, dst, "src/web/index.html")
			if body != "v1" {
				t.Errorf("index.html = %q, want v1 (entries %v)", body, names)
			}
			for _, n := range names {
				if !strings.HasPrefix(n, "src/") || strings.Contains(n, ".git/") {
					t.Errorf("unexpected entry %q", n)
				}
			}

			if _, err := c.Clone(context.Background(), base+"/app.git", "feature", dst); err != nil {
				t.Fatal(err)
			}
			if _, body := files(t, dst, "src/web/index.html"); body != "feature" {
				t.Errorf("feature branch index.html = %q", body)
			}

			_, err = c.Clone(context.Background(), base+"/app.git", "nope", dst)
			if err == nil || !strings.Contains(err.Error(), "not found") {
				t.Errorf("missing branch: %v", err)
			}
			_, err = c.Clone(context.Background(), base+"/missing.git", "", dst)
			if err == nil || !strings.Contains(err.Error(), "not found") {
				t.Errorf("missing repo: %v", err)
			}
		})
	}
}

func TestCloneRejectsBadInput(t *testing.T) {
	c := &Cloner{}
	dst := filepath.Join(t.TempDir(), "x.tar.gz")
	if _, err := c.Clone(context.Background(), "file:///etc", "", dst); err == nil {
		t.Error("file URL accepted")
	}
	if _, err := c.Clone(context.Background(), "https://example.com/r.git", "--upload-pack=touch /tmp/x", dst); err == nil {
		t.Error("option-like ref accepted")
	}
	c.Git = "parcel-no-such-git"
	if _, err := c.Clone(context.Background(), "https://example.com/r.git", "main", dst); err != ErrNoGit {
		t.Errorf("missing git: %v", err)
	}
}
