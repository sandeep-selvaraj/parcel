package builder

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Limits on uploaded sources, so a bad upload can't fill the disk.
var (
	MaxSourceBytes int64 = 2 << 30 // 2 GiB uncompressed
	MaxSourceFiles       = 200_000
)

// Extract unpacks a gzipped tarball into dst, rejecting entries that would
// land outside dst (absolute paths, "..", or symlinks pointing out).
// strip removes that many leading path components from every entry, like
// tar --strip-components (GitHub tarballs wrap everything in one folder).
func Extract(tarball, dst string, strip int) error {
	f, err := os.Open(tarball)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("source is not a gzipped tarball: %w", err)
	}
	defer gz.Close()
	return extractTar(tar.NewReader(gz), dst, strip)
}

// stripPath drops the first n components of a slash-separated path,
// returning "" when nothing is left.
func stripPath(name string, n int) string {
	name = strings.TrimPrefix(name, "./")
	for i := 0; i < n; i++ {
		j := strings.IndexByte(name, '/')
		if j < 0 {
			return ""
		}
		name = name[j+1:]
	}
	return name
}

func extractTar(tr *tar.Reader, dst string, strip int) error {
	dst, err := filepath.Abs(dst)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o750); err != nil {
		return err
	}
	var total int64
	var files int
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read source archive: %w", err)
		}
		files++
		if files > MaxSourceFiles {
			return fmt.Errorf("source has more than %d files", MaxSourceFiles)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			continue // GitHub tarballs carry a pax header with the commit
		}
		name := stripPath(hdr.Name, strip)
		if name == "" {
			continue
		}
		target, err := within(dst, name)
		if err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o750); err != nil {
				return err
			}
		case tar.TypeReg:
			total += hdr.Size
			if total > MaxSourceBytes {
				return fmt.Errorf("source is larger than %d MiB", MaxSourceBytes>>20)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
				return err
			}
			mode := os.FileMode(0o644)
			if hdr.Mode&0o111 != 0 {
				mode = 0o755
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return err
			}
			_, err = io.Copy(out, io.LimitReader(tr, hdr.Size))
			if cerr := out.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
		case tar.TypeSymlink:
			// Resolve relative to the link's directory; it must stay inside dst.
			if filepath.IsAbs(hdr.Linkname) {
				return fmt.Errorf("symlink %s points to absolute path %s", hdr.Name, hdr.Linkname)
			}
			if _, err := within(dst, filepath.Join(filepath.Dir(name), hdr.Linkname)); err != nil {
				return fmt.Errorf("symlink %s escapes the source directory", hdr.Name)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
				return err
			}
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return err
			}
		default:
			// Skip hard links, devices, FIFOs: never needed for app source.
		}
	}
}

// within joins name onto root and errors if the result leaves root.
func within(root, name string) (string, error) {
	if filepath.IsAbs(name) || strings.HasPrefix(name, "/") {
		return "", fmt.Errorf("archive entry %q has an absolute path", name)
	}
	p := filepath.Join(root, name)
	if p != root && !strings.HasPrefix(p, root+string(filepath.Separator)) {
		return "", fmt.Errorf("archive entry %q escapes the source directory", name)
	}
	return p, nil
}
