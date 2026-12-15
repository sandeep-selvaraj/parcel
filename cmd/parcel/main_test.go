package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(root, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func tarNames(t *testing.T, data []byte) []string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			names = append(names, h.Name)
		}
	}
	sort.Strings(names)
	return names
}

func TestPackRespectsIgnores(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"package.json":            "{}",
		"src/index.js":            "1",
		"node_modules/x/index.js": "dep",
		".git/HEAD":               "ref",
		".env":                    "SECRET=1",
		".env.local":              "SECRET=2",
		".env.example":            "SECRET=",
		"logs/app.log":            "noise",
		"public/logo.png":         "png",
		".parcelignore":           "# local stuff\nlogs/\n*.png\n!.env.example\n",
	})
	var buf bytes.Buffer
	st, err := pack(root, &buf)
	if err != nil {
		t.Fatal(err)
	}
	got := tarNames(t, buf.Bytes())
	want := []string{".env.example", ".parcelignore", "package.json", "src/index.js"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("packed %v, want %v", got, want)
	}
	if st.Files != len(want) {
		t.Fatalf("stats files = %d", st.Files)
	}
}

func TestReadSSE(t *testing.T) {
	stream := ": keepalive\n\nevent: log\ndata: line one\n\nevent: log\ndata: a\ndata: b\n\nevent: status\ndata: {\"status\":\"ready\"}\n\n"
	var got []sseEvent
	err := readSSE(strings.NewReader(stream), func(e sseEvent) error {
		got = append(got, e)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []sseEvent{{"log", "line one"}, {"log", "a\nb"}, {"status", `{"status":"ready"}`}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %+v", got)
	}
}

func TestResolveProject(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "My Cool_App!")
	os.MkdirAll(dir, 0o755)

	name, linked, err := resolveProject("", dir)
	if err != nil || name != "my-cool-app" || linked {
		t.Fatalf("from dir name: %q %v %v", name, linked, err)
	}
	if err := writeLink(dir, "blog"); err != nil {
		t.Fatal(err)
	}
	name, linked, _ = resolveProject("", dir)
	if name != "blog" || !linked {
		t.Fatalf("from link: %q %v", name, linked)
	}
	name, _, _ = resolveProject("override", dir)
	if name != "override" {
		t.Fatalf("flag ignored: %q", name)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, ".parcel", ".gitignore")); string(b) != "*\n" {
		t.Fatal(".parcel not git-ignored")
	}
}

func TestParseFlagsInterspersed(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	preview := fs.Bool("preview", false, "")
	pos := parseFlags(fs, []string{"A=1", "--preview", "B=2"})
	if !*preview || !reflect.DeepEqual(pos, []string{"A=1", "B=2"}) {
		t.Fatalf("preview=%v pos=%v", *preview, pos)
	}
}

func TestSlugify(t *testing.T) {
	for in, want := range map[string]string{
		"my-app":                "my-app",
		"My_App 2":              "my-app-2",
		"--x--":                 "x",
		strings.Repeat("a", 50): strings.Repeat("a", 40),
	} {
		if got := slugify(in); got != want {
			t.Errorf("slugify(%q) = %q, want %q", in, got, want)
		}
	}
}
