// Package update finds new Parcel releases on GitHub and installs them.
//
// Releases are the archives install.sh uses (parceld_linux_<arch>.tar.gz)
// plus checksums.txt. An archive is only installed if its SHA-256 matches
// checksums.txt and the new binary runs.
package update

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultRepo publishes Parcel's releases.
const DefaultRepo = "sandeep-selvaraj/parcel"

// maxBinary caps the extracted binary's size.
const maxBinary = 256 << 20

// Client talks to GitHub.
type Client struct {
	Repo string // owner/name; default DefaultRepo
	// API and Web are GitHub's base URLs (overridable for tests).
	API, Web string
	HTTP     *http.Client
	// Arch picks the archive; default the running architecture.
	Arch string
}

func (c *Client) repo() string {
	if c.Repo != "" {
		return c.Repo
	}
	return DefaultRepo
}

func (c *Client) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

func (c *Client) api() string {
	if c.API != "" {
		return strings.TrimSuffix(c.API, "/")
	}
	return "https://api.github.com"
}

func (c *Client) web() string {
	if c.Web != "" {
		return strings.TrimSuffix(c.Web, "/")
	}
	return "https://github.com"
}

// Release is a published version.
type Release struct {
	Version     string `json:"version"` // e.g. "v0.4.0"
	URL         string `json:"url"`     // release notes
	PublishedAt string `json:"published_at"`
}

// Latest returns the newest published (non-draft, non-prerelease) release.
func (c *Client) Latest(ctx context.Context) (Release, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, c.api()+"/repos/"+c.repo()+"/releases/latest", nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "parcel-update")
	resp, err := c.client().Do(req)
	if err != nil {
		return Release{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return Release{}, fmt.Errorf("%s has no published releases", c.repo())
	}
	if resp.StatusCode != http.StatusOK {
		return Release{}, fmt.Errorf("GitHub answered %s", resp.Status)
	}
	var r struct {
		TagName     string `json:"tag_name"`
		HTMLURL     string `json:"html_url"`
		PublishedAt string `json:"published_at"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&r); err != nil {
		return Release{}, err
	}
	if r.TagName == "" {
		return Release{}, errors.New("release has no tag")
	}
	return Release{Version: r.TagName, URL: r.HTMLURL, PublishedAt: r.PublishedAt}, nil
}

// AssetName is the archive for this machine.
func (c *Client) AssetName() string {
	arch := c.Arch
	if arch == "" {
		arch = goruntime.GOARCH
	}
	return "parceld_linux_" + arch + ".tar.gz"
}

// Download fetches version's archive, verifies it against checksums.txt
// and extracts parceld into dir, returning its path.
func (c *Client) Download(ctx context.Context, version, dir string) (string, error) {
	base := c.web() + "/" + c.repo() + "/releases/download/" + version + "/"
	asset := c.AssetName()

	sums, err := c.get(ctx, base+"checksums.txt", 1<<20)
	if err != nil {
		return "", fmt.Errorf("download checksums.txt: %w", err)
	}
	want := ""
	for _, line := range strings.Split(string(sums), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && f[1] == asset {
			want = strings.ToLower(f[0])
		}
	}
	if want == "" {
		return "", fmt.Errorf("checksums.txt has no entry for %s (is there a build for this architecture?)", asset)
	}

	archive := filepath.Join(dir, asset)
	if err := c.fetch(ctx, base+asset, archive); err != nil {
		return "", fmt.Errorf("download %s: %w", asset, err)
	}
	defer os.Remove(archive)
	got, err := fileSHA256(archive)
	if err != nil {
		return "", err
	}
	if got != want {
		return "", fmt.Errorf("checksum mismatch for %s: got %s, want %s; refusing to install", asset, got, want)
	}
	return extract(archive, dir)
}

func (c *Client) get(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	req.Header.Set("User-Agent", "parcel-update")
	resp, err := c.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s", resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}

func (c *Client) fetch(ctx context.Context, url, dst string) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	req.Header.Set("User-Agent", "parcel-update")
	resp, err := c.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s", resp.Status)
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, io.LimitReader(resp.Body, maxBinary)); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// extract writes the archive's top-level parceld binary to dir.
func extract(archive, dir string) (string, error) {
	f, err := os.Open(archive)
	if err != nil {
		return "", err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return "", errors.New("archive has no parceld binary")
		}
		if err != nil {
			return "", err
		}
		if h.Typeflag != tar.TypeReg || filepath.Clean(h.Name) != "parceld" {
			continue
		}
		if h.Size > maxBinary {
			return "", errors.New("parceld in the archive is implausibly large")
		}
		dst := filepath.Join(dir, "parceld.new")
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			return "", err
		}
		if _, err := io.Copy(out, io.LimitReader(tr, maxBinary)); err != nil {
			out.Close()
			return "", err
		}
		return dst, out.Close()
	}
}

// Install checks newBin runs, then atomically replaces target with it.
// It returns what `newBin version` printed.
func Install(ctx context.Context, newBin, target string) (string, error) {
	out, err := exec.CommandContext(ctx, newBin, "version").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("the new binary doesn't run on this machine: %v: %s", err, strings.TrimSpace(string(out)))
	}
	// Copy next to the target so the final rename is atomic (same
	// filesystem), and a running parceld keeps its old inode.
	staged := target + ".new"
	if err := copyFile(newBin, staged, 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(staged, target); err != nil {
		os.Remove(staged)
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// Newer reports whether latest is a later version than current. Dev
// builds and unparseable versions are never "older".
func Newer(current, latest string) bool {
	c, ok1 := parse(current)
	l, ok2 := parse(latest)
	if !ok1 || !ok2 {
		return false
	}
	for i := range c {
		if l[i] != c[i] {
			return l[i] > c[i]
		}
	}
	return false
}

func parse(v string) ([3]int, bool) {
	var out [3]int
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	v, _, _ = strings.Cut(v, "-") // pre-release suffix
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// Status is the result of the last background check.
type Status struct {
	Current   string   `json:"current"`
	Latest    *Release `json:"latest,omitempty"`
	Available bool     `json:"available"`
	CheckedAt string   `json:"checked_at,omitempty"`
	Error     string   `json:"error,omitempty"`
	Disabled  bool     `json:"disabled,omitempty"`
}

// Checker periodically looks for a newer release.
type Checker struct {
	Client  *Client
	Current string
	// Disabled skips checks (PARCEL_UPDATE_CHECK=off).
	Disabled bool

	mu     sync.Mutex
	status Status
}

// Status returns the last check's result.
func (c *Checker) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.status
	s.Current, s.Disabled = c.Current, c.Disabled
	return s
}

// Check looks for a newer release now.
func (c *Checker) Check(ctx context.Context) Status {
	if c.Disabled {
		return c.Status()
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rel, err := c.Client.Latest(ctx)
	c.mu.Lock()
	c.status.CheckedAt = time.Now().UTC().Format(time.RFC3339)
	if err != nil {
		c.status.Error = err.Error()
	} else {
		c.status.Error = ""
		c.status.Latest = &rel
		c.status.Available = Newer(c.Current, rel.Version)
	}
	c.mu.Unlock()
	return c.Status()
}

// Loop checks after delay and then every interval.
func (c *Checker) Loop(ctx context.Context, delay, interval time.Duration) {
	if c.Disabled {
		return
	}
	t := time.NewTimer(delay)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		c.Check(ctx)
		t.Reset(interval)
	}
}
