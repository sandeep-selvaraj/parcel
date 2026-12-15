package builder

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type entry struct {
	name, body, link string
	typ              byte
}

func makeTarball(t *testing.T, entries ...entry) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		hdr := &tar.Header{Name: e.name, Typeflag: typ, Mode: 0o644, Size: int64(len(e.body)), Linkname: e.link}
		if typ == tar.TypeXGlobalHeader {
			hdr = &tar.Header{Typeflag: typ, PAXRecords: map[string]string{"comment": "abc123"}}
		}
		if typ != tar.TypeReg {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			tw.Write([]byte(e.body))
		}
	}
	tw.Close()
	gz.Close()
	p := filepath.Join(t.TempDir(), "src.tar.gz")
	os.WriteFile(p, buf.Bytes(), 0o600)
	return p
}

func TestExtractRejectsEscapes(t *testing.T) {
	cases := map[string]entry{
		"dotdot":         {name: "../evil", body: "x"},
		"nested dotdot":  {name: "a/../../evil", body: "x"},
		"absolute":       {name: "/etc/evil", body: "x"},
		"abs symlink":    {name: "link", typ: tar.TypeSymlink, link: "/etc/passwd"},
		"escape symlink": {name: "a/link", typ: tar.TypeSymlink, link: "../../etc"},
	}
	for name, e := range cases {
		t.Run(name, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "out")
			if err := Extract(makeTarball(t, e), dst, 0); err == nil {
				t.Fatalf("extracted %+v without error", e)
			}
		})
	}
}

func TestExtractWritesFilesAndSafeSymlinks(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "out")
	err := Extract(makeTarball(t,
		entry{name: "app/", typ: tar.TypeDir},
		entry{name: "app/index.js", body: "console.log(1)"},
		entry{name: "app/current", typ: tar.TypeSymlink, link: "index.js"},
	), dst, 0)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dst, "app/current"))
	if err != nil || string(b) != "console.log(1)" {
		t.Fatalf("symlink read = %q, %v", b, err)
	}
}

type call struct {
	env  []string
	name string
	args []string
}

func fakeRunner(calls *[]call, fail string) Runner {
	return func(_ context.Context, env []string, log io.Writer, name string, args ...string) error {
		*calls = append(*calls, call{env, filepath.Base(name), args})
		io.WriteString(log, "fake output from "+filepath.Base(name)+"\n")
		if fail != "" && filepath.Base(name) == fail {
			return errors.New("exit status 1")
		}
		return nil
	}
}

func TestBuildDockerfile(t *testing.T) {
	var calls []call
	var log bytes.Buffer
	d := &Docker{DockerHost: "unix:///run/docker.sock", Run: fakeRunner(&calls, "")}
	work := filepath.Join(t.TempDir(), "work")
	res, err := d.Build(context.Background(), Request{
		Source:  makeTarball(t, entry{name: "Dockerfile", body: "FROM scratch"}),
		WorkDir: work, Tag: "parcel/web:abc", Log: &log,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Strategy != StrategyDockerfile || len(calls) != 1 {
		t.Fatalf("res=%+v calls=%+v", res, calls)
	}
	args := strings.Join(calls[0].args, " ")
	for _, want := range []string{"buildx build --load", "--tag parcel/web:abc", "--file " + work + "/Dockerfile", " " + work} {
		if !strings.Contains(args, want) {
			t.Errorf("args %q missing %q", args, want)
		}
	}
	if !strings.Contains(strings.Join(calls[0].env, " "), "DOCKER_HOST=unix:///run/docker.sock") {
		t.Errorf("DOCKER_HOST not passed: %v", calls[0].env)
	}
	if !strings.Contains(log.String(), "fake output from docker") {
		t.Errorf("build output not logged: %q", log.String())
	}
}

func TestBuildRailpackWithRootDir(t *testing.T) {
	var calls []call
	d := &Docker{
		Run:      fakeRunner(&calls, ""),
		LookPath: func(string) (string, error) { return "/usr/local/bin/railpack", nil },
	}
	work := filepath.Join(t.TempDir(), "work")
	res, err := d.Build(context.Background(), Request{
		Source:  makeTarball(t, entry{name: "apps/web/package.json", body: "{}"}),
		WorkDir: work, RootDir: "apps/web", Tag: "parcel/web:abc", Log: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Strategy != StrategyRailpack || len(calls) != 2 {
		t.Fatalf("res=%+v calls=%+v", res, calls)
	}
	if calls[0].name != "railpack" || calls[0].args[0] != "prepare" || calls[0].args[1] != work+"/apps/web" {
		t.Errorf("railpack call = %+v", calls[0])
	}
	args := strings.Join(calls[1].args, " ")
	if !strings.Contains(args, "BUILDKIT_SYNTAX="+RailpackFrontend) || !strings.HasSuffix(args, work+"/apps/web") {
		t.Errorf("buildx args = %q", args)
	}
}

func TestBuildErrors(t *testing.T) {
	noRailpack := func(string) (string, error) { return "", exec.ErrNotFound }
	tests := []struct {
		name    string
		req     Request
		d       *Docker
		wantErr string
	}{
		{"railpack missing", Request{}, &Docker{LookPath: noRailpack}, "railpack is not installed"},
		{"bad root dir", Request{RootDir: "missing"}, &Docker{}, `root directory "missing" not found`},
		{"escaping root dir", Request{RootDir: "../.."}, &Docker{}, "escapes"},
		{"dockerfile required", Request{Strategy: StrategyDockerfile}, &Docker{}, "Dockerfile does not exist"},
		{"build fails", Request{Strategy: StrategyRailpack}, &Docker{
			LookPath: func(string) (string, error) { return "railpack", nil },
		}, "docker build failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls []call
			tt.d.Run = fakeRunner(&calls, "docker")
			tt.req.Source = makeTarball(t, entry{name: "index.js", body: "1"})
			tt.req.WorkDir = filepath.Join(t.TempDir(), "w")
			tt.req.Tag, tt.req.Log = "t", io.Discard
			_, err := tt.d.Build(context.Background(), tt.req)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestExtractStripComponents(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "out")
	// Shaped like a GitHub tarball: pax header, then one wrapper folder.
	err := Extract(makeTarball(t,
		entry{name: "pax_global_header", typ: tar.TypeXGlobalHeader},
		entry{name: "acme-site-abc123/", typ: tar.TypeDir},
		entry{name: "acme-site-abc123/index.html", body: "<h1>hi</h1>"},
		entry{name: "acme-site-abc123/docs/a.md", body: "a"},
	), dst, 1)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "index.html")); err != nil || string(b) != "<h1>hi</h1>" {
		t.Fatalf("index.html = %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(dst, "docs/a.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst, "acme-site-abc123")); err == nil {
		t.Fatal("wrapper folder not stripped")
	}
}

func TestBuildStaticPlainFiles(t *testing.T) {
	var calls []call
	d := &Docker{Run: fakeRunner(&calls, "")}
	out := filepath.Join(t.TempDir(), "site")
	var log bytes.Buffer
	res, err := d.BuildStatic(context.Background(), StaticRequest{
		Source: makeTarball(t,
			entry{name: "index.html", body: "<h1>home</h1>"},
			entry{name: "css/app.css", body: "body{}"},
		),
		WorkDir: filepath.Join(t.TempDir(), "w"), OutDir: out, Log: &log,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Strategy != StrategyStatic || len(calls) != 0 {
		t.Fatalf("res=%+v calls=%v (plain sites must not run docker)", res, calls)
	}
	if b, _ := os.ReadFile(filepath.Join(out, "css/app.css")); string(b) != "body{}" {
		t.Fatalf("css = %q", b)
	}
	st, _ := os.Stat(filepath.Join(out, "index.html"))
	if st.Mode().Perm() != 0o644 {
		t.Fatalf("index.html mode = %v, want world-readable 0644", st.Mode().Perm())
	}
}

func TestBuildStaticWithPackageScript(t *testing.T) {
	var calls []call
	d := &Docker{Run: func(ctx context.Context, env []string, log io.Writer, name string, args ...string) error {
		calls = append(calls, call{env, name, args})
		// Simulate BuildKit's local exporter writing the output.
		for i, a := range args {
			if a == "--output" {
				dest := strings.TrimPrefix(args[i+1], "type=local,dest=")
				os.MkdirAll(dest, 0o700)
				os.WriteFile(filepath.Join(dest, "index.html"), []byte("built"), 0o600)
			}
		}
		return nil
	}}
	work := filepath.Join(t.TempDir(), "w")
	out := filepath.Join(t.TempDir(), "site")
	res, err := d.BuildStatic(context.Background(), StaticRequest{
		Source: makeTarball(t,
			entry{name: "package.json", body: `{"scripts":{"build":"vite build"}}`},
			entry{name: "pnpm-lock.yaml", body: "lockfileVersion: 9"},
		),
		WorkDir: work, OutDir: out, OutputDir: "dist", Log: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Strategy != StrategyStaticNode || len(calls) != 1 {
		t.Fatalf("res=%+v calls=%d", res, len(calls))
	}
	df, _ := os.ReadFile(filepath.Join(work, ".parcel-static.Dockerfile"))
	for _, want := range []string{"FROM node:22-alpine AS build", "pnpm install --frozen-lockfile", "RUN pnpm run build", "out='dist'", "FROM scratch"} {
		if !strings.Contains(string(df), want) {
			t.Errorf("Dockerfile missing %q:\n%s", want, df)
		}
	}
	if st, _ := os.Stat(filepath.Join(out, "index.html")); st == nil || st.Mode().Perm() != 0o644 {
		t.Fatal("exported files not made world-readable")
	}
}

func TestBuildStaticRejectsEscapingOutputDir(t *testing.T) {
	d := &Docker{}
	_, err := d.BuildStatic(context.Background(), StaticRequest{
		Source:  makeTarball(t, entry{name: "index.html", body: "x"}),
		WorkDir: filepath.Join(t.TempDir(), "w"), OutDir: filepath.Join(t.TempDir(), "o"),
		OutputDir: "../../etc", Log: io.Discard,
	})
	if err == nil || !strings.Contains(err.Error(), "escapes") {
		t.Fatalf("err = %v", err)
	}
}

func TestDetectPackageManager(t *testing.T) {
	for lock, want := range map[string]string{
		"bun.lockb": "bun install", "pnpm-lock.yaml": "pnpm install", "yarn.lock": "yarn install",
		"package-lock.json": "npm ci", "": "npm install",
	} {
		dir := t.TempDir()
		if lock != "" {
			os.WriteFile(filepath.Join(dir, lock), nil, 0o600)
		}
		if got := detectPackageManager(dir).install; !strings.Contains(got, want) {
			t.Errorf("%q: install = %q, want %q", lock, got, want)
		}
	}
}
