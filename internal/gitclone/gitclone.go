// Package gitclone fetches a public git repository's branch as a gzipped
// tarball, for projects that deploy from a git URL without the GitHub App.
//
// It runs the git binary with a locked-down environment: only http and
// https transports, no user or system config (so no credential helpers,
// hooks or LFS filters), and no interactive prompts. Private repositories
// are deliberately unsupported: they fail as "not found".
package gitclone

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// ValidURL checks and normalizes a repository URL: http or https, a host,
// and no credentials, query or fragment.
func ValidURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", errors.New("git URL must start with https:// (e.g. https://github.com/owner/repo)")
	}
	if u.User != nil {
		return "", errors.New("git URL must not contain a username or token; only public repositories are supported")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("git URL must not have a query or fragment")
	}
	if strings.ContainsAny(raw, " \t\r\n") {
		return "", errors.New("git URL must not contain spaces")
	}
	return u.String(), nil
}

var refRE = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`)

// ValidRef reports whether ref is a plausible branch or tag name.
func ValidRef(ref string) bool {
	return refRE.MatchString(ref) && !strings.Contains(ref, "..") && !strings.HasPrefix(ref, "-")
}

// Cloner clones repositories with the git binary.
type Cloner struct {
	// Git is the git binary; default "git" from PATH.
	Git string
	// Timeout bounds a whole clone; default 10 minutes.
	Timeout time.Duration
}

// ErrNoGit means git isn't installed on the server.
var ErrNoGit = errors.New("git is not installed on the server (install it, e.g. apt-get install git)")

// Clone fetches ref (a branch or tag; "" for the default branch) of
// repoURL and writes it to dst as a .tar.gz with one top-level folder.
// It returns the commit SHA.
func (c *Cloner) Clone(ctx context.Context, repoURL, ref, dst string) (string, error) {
	repoURL, err := ValidURL(repoURL)
	if err != nil {
		return "", err
	}
	if ref != "" && !ValidRef(ref) {
		return "", fmt.Errorf("invalid branch %q", ref)
	}
	git := c.Git
	if git == "" {
		git = "git"
	}
	if git, err = exec.LookPath(git); err != nil {
		return "", ErrNoGit
	}
	timeout := c.Timeout
	if timeout == 0 {
		timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	tmp, err := os.MkdirTemp("", "parcel-clone-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	src := filepath.Join(tmp, "src")
	run := func(dir string, args ...string) (string, error) {
		sub := args[0]
		args = append([]string{
			"-c", "credential.helper=", "-c", "core.hooksPath=/dev/null",
			"-c", "protocol.allow=never", "-c", "protocol.https.allow=always", "-c", "protocol.http.allow=always",
		}, args...)
		cmd := exec.CommandContext(ctx, git, args...)
		cmd.Dir = dir
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"), "HOME=" + tmp,
			"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS=",
			"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
			"GIT_ALLOW_PROTOCOL=http:https", "GIT_LFS_SKIP_SMUDGE=1",
		}
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		if err := cmd.Run(); err != nil {
			if ctx.Err() != nil {
				return "", fmt.Errorf("git %s timed out after %s", sub, timeout)
			}
			return "", gitError(errb.String(), err)
		}
		return strings.TrimSpace(out.String()), nil
	}

	clone := []string{"clone", "--quiet", "--single-branch", "--no-tags"}
	if ref != "" {
		clone = append(clone, "--branch", ref)
	}
	if _, err := run(tmp, append(append(clone, "--depth", "1"), "--", repoURL, src)...); err != nil {
		// Dumb HTTP servers can't do shallow clones; fetch everything.
		if !strings.Contains(err.Error(), "shallow") {
			return "", err
		}
		os.RemoveAll(src)
		if _, err := run(tmp, append(clone, "--", repoURL, src)...); err != nil {
			return "", err
		}
	}
	sha, err := run(src, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	part := dst + ".part"
	if _, err := run(src, "archive", "--format=tar.gz", "--prefix=src/", "-o", part, "HEAD"); err != nil {
		os.Remove(part)
		return "", err
	}
	if err := os.Rename(part, dst); err != nil {
		os.Remove(part)
		return "", err
	}
	return sha, nil
}

// gitError turns git's stderr into a short, useful message.
func gitError(stderr string, err error) error {
	msg := strings.TrimSpace(stderr)
	low := strings.ToLower(msg)
	switch {
	case strings.Contains(low, "remote branch") && strings.Contains(low, "not found"):
		return errors.New("branch not found in the repository")
	case strings.Contains(low, "not found") || strings.Contains(low, "authentication") ||
		strings.Contains(low, "could not read username") || strings.Contains(low, "terminal prompts disabled"):
		return errors.New("repository not found, or it's private (only public repositories can be cloned by URL)")
	case strings.Contains(low, "could not resolve host"):
		return errors.New("could not resolve the repository's host")
	}
	// Keep the last line or two; git's output can be long.
	lines := strings.Split(msg, "\n")
	if len(lines) > 2 {
		lines = lines[len(lines)-2:]
	}
	if msg = strings.Join(lines, " "); msg == "" {
		return err
	}
	return errors.New(strings.TrimPrefix(msg, "fatal: "))
}
