package main

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// defaultIgnores are never uploaded: VCS data, dependencies and build
// output that the server rebuilds anyway, and local secrets.
var defaultIgnores = []string{
	".git", ".hg", ".svn",
	"node_modules", ".next", ".nuxt", ".svelte-kit", ".turbo", ".vercel", ".parcel",
	"__pycache__", ".venv", "venv", ".pytest_cache", ".mypy_cache",
	".DS_Store", "Thumbs.db",
	".env", ".env.*",
}

// ignorer decides which paths to leave out of the upload. Patterns come
// from defaultIgnores plus a .parcelignore file: one glob per line,
// "#" comments, matched against the base name or the slash-separated
// path relative to the root (a trailing "/" is ignored). "!pattern"
// re-includes something a default would drop, e.g. "!.env.example".
type ignorer struct {
	patterns []string
	negates  []string
}

func loadIgnorer(root string) (*ignorer, error) {
	ig := &ignorer{patterns: append([]string(nil), defaultIgnores...)}
	f, err := os.Open(filepath.Join(root, ".parcelignore"))
	if os.IsNotExist(err) {
		return ig, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimSuffix(strings.TrimPrefix(line, "/"), "/")
		if neg, ok := strings.CutPrefix(line, "!"); ok {
			ig.negates = append(ig.negates, neg)
			continue
		}
		ig.patterns = append(ig.patterns, line)
	}
	return ig, sc.Err()
}

func matchAny(patterns []string, rel string) bool {
	base := path.Base(rel)
	for _, p := range patterns {
		if ok, _ := path.Match(p, base); ok {
			return true
		}
		if ok, _ := path.Match(p, rel); ok {
			return true
		}
	}
	return false
}

// ignored reports whether rel (slash-separated, relative to root) is excluded.
func (ig *ignorer) ignored(rel string) bool {
	return matchAny(ig.patterns, rel) && !matchAny(ig.negates, rel)
}

// packStats summarizes an upload.
type packStats struct {
	Files int
	Bytes int64
}

// pack writes root as a gzipped tarball to w.
func pack(root string, w io.Writer) (packStats, error) {
	var st packStats
	ig, err := loadIgnorer(root)
	if err != nil {
		return st, err
	}
	gz, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
	tw := tar.NewWriter(gz)

	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil || rel == "." {
			return err
		}
		rel = filepath.ToSlash(rel)
		if ig.ignored(rel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		var link string
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			if link, err = os.Readlink(p); err != nil {
				return err
			}
		case info.IsDir(), info.Mode().IsRegular():
		default:
			return nil // sockets, devices, etc.
		}
		hdr, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		hdr.Name = rel
		if info.IsDir() {
			hdr.Name += "/"
		}
		// Reproducible, anonymous archives.
		hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname = 0, 0, "", ""
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		n, err := io.Copy(tw, f)
		f.Close()
		st.Files++
		st.Bytes += n
		return err
	})
	if err != nil {
		return st, err
	}
	if err := tw.Close(); err != nil {
		return st, err
	}
	return st, gz.Close()
}
