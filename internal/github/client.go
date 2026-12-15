// Package github connects Parcel to a GitHub App: it turns push and pull
// request webhooks into deployments, fetches source tarballs, and reports
// results back as commit statuses and PR comments.
//
// Setup: create a GitHub App with a webhook pointing at
// https://<PARCEL_API_DOMAIN>/webhooks/github, permissions Contents: read,
// Commit statuses: read & write, Pull requests: read & write, and events
// Push and Pull request. Install it on your repos, then connect a project
// with `parcel git connect owner/repo`.
package github

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultAPIURL is github.com's REST API.
const DefaultAPIURL = "https://api.github.com"

// MaxTarballBytes caps a downloaded source tarball.
var MaxTarballBytes int64 = 1 << 30

// Client calls the GitHub API as a GitHub App.
type Client struct {
	AppID  int64
	Key    *rsa.PrivateKey
	APIURL string
	HTTP   *http.Client
	// Now is swappable for tests.
	Now func() time.Time

	mu     sync.Mutex
	tokens map[int64]cachedToken
}

type cachedToken struct {
	token   string
	expires time.Time
}

// NewClient returns a Client for an App.
func NewClient(appID int64, key *rsa.PrivateKey, apiURL string) *Client {
	if apiURL == "" {
		apiURL = DefaultAPIURL
	}
	return &Client{
		AppID: appID, Key: key, APIURL: strings.TrimSuffix(apiURL, "/"),
		HTTP: &http.Client{Timeout: 5 * time.Minute}, Now: time.Now,
		tokens: map[int64]cachedToken{},
	}
}

// LoadPrivateKey reads the App's PEM private key (PKCS#1 or PKCS#8).
func LoadPrivateKey(path string) (*rsa.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read GitHub App key: %w", err)
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, fmt.Errorf("%s is not a PEM file", path)
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse GitHub App key: %w", err)
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("GitHub App key is not an RSA key")
	}
	return rk, nil
}

// appJWT returns a short-lived token authenticating as the App itself.
func (c *Client) appJWT() (string, error) {
	now := c.Now()
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, _ := json.Marshal(map[string]any{
		"iat": now.Add(-60 * time.Second).Unix(), // allow for clock drift
		"exp": now.Add(9 * time.Minute).Unix(),
		"iss": strconv.FormatInt(c.AppID, 10),
	})
	signing := header + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, c.Key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + enc.EncodeToString(sig), nil
}

// installationToken returns a cached or fresh token for an installation.
func (c *Client) installationToken(ctx context.Context, installationID int64) (string, error) {
	if installationID == 0 {
		return "", errors.New("the GitHub App isn't installed on this repository (no installation ID yet); " +
			"install it, then push again")
	}
	c.mu.Lock()
	if t, ok := c.tokens[installationID]; ok && c.Now().Before(t.expires.Add(-5*time.Minute)) {
		c.mu.Unlock()
		return t.token, nil
	}
	c.mu.Unlock()

	jwt, err := c.appJWT()
	if err != nil {
		return "", err
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	path := fmt.Sprintf("/app/installations/%d/access_tokens", installationID)
	if err := c.call(ctx, jwt, http.MethodPost, path, nil, &out); err != nil {
		return "", fmt.Errorf("get installation token: %w", err)
	}
	c.mu.Lock()
	c.tokens[installationID] = cachedToken{token: out.Token, expires: out.ExpiresAt}
	c.mu.Unlock()
	return out.Token, nil
}

// APIError is a non-2xx GitHub response.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return fmt.Sprintf("GitHub API %d: %s", e.Status, e.Message) }

func (c *Client) newRequest(ctx context.Context, token, method, path string, body any) (*http.Request, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.APIURL+path, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "parcel")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

func (c *Client) call(ctx context.Context, token, method, path string, body, out any) error {
	req, err := c.newRequest(ctx, token, method, path, body)
	if err != nil {
		return err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		var e struct {
			Message string `json:"message"`
		}
		msg := strings.TrimSpace(string(raw))
		if json.Unmarshal(raw, &e) == nil && e.Message != "" {
			msg = e.Message
		}
		return &APIError{Status: resp.StatusCode, Message: msg}
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// repoPath validates "owner/name" and returns it escaped for a URL path.
func repoPath(repo string) (string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", fmt.Errorf("invalid repository %q, want owner/name", repo)
	}
	return url.PathEscape(owner) + "/" + url.PathEscape(name), nil
}

// DownloadTarball saves repo at sha as a gzipped tarball to dst.
func (c *Client) DownloadTarball(ctx context.Context, installationID int64, repo, sha, dst string) error {
	rp, err := repoPath(repo)
	if err != nil {
		return err
	}
	token, err := c.installationToken(ctx, installationID)
	if err != nil {
		return err
	}
	req, err := c.newRequest(ctx, token, http.MethodGet, "/repos/"+rp+"/tarball/"+url.PathEscape(sha), nil)
	if err != nil {
		return err
	}
	// GitHub redirects to a pre-signed codeload URL; Go drops the
	// Authorization header on that cross-host redirect, as it should.
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return &APIError{Status: resp.StatusCode, Message: strings.TrimSpace(string(msg))}
	}
	tmp := dst + ".part"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(resp.Body, MaxTarballBytes+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > MaxTarballBytes {
		err = fmt.Errorf("repository tarball exceeds %d MiB", MaxTarballBytes>>20)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

// SetStatus sets a commit status.
func (c *Client) SetStatus(ctx context.Context, installationID int64, repo, sha, state, targetURL, description, statusContext string) error {
	rp, err := repoPath(repo)
	if err != nil {
		return err
	}
	token, err := c.installationToken(ctx, installationID)
	if err != nil {
		return err
	}
	if len(description) > 140 {
		description = description[:139] + "…"
	}
	body := map[string]string{"state": state, "description": description, "context": statusContext}
	if targetURL != "" {
		body["target_url"] = targetURL
	}
	return c.call(ctx, token, http.MethodPost, "/repos/"+rp+"/statuses/"+url.PathEscape(sha), body, nil)
}

// UpsertComment creates a PR comment containing marker, or edits the
// existing one, so each project keeps a single up-to-date comment.
func (c *Client) UpsertComment(ctx context.Context, installationID int64, repo string, pr int, marker, body string) error {
	rp, err := repoPath(repo)
	if err != nil {
		return err
	}
	token, err := c.installationToken(ctx, installationID)
	if err != nil {
		return err
	}
	body = marker + "\n" + body
	for page := 1; page <= 10; page++ {
		var comments []struct {
			ID   int64  `json:"id"`
			Body string `json:"body"`
		}
		path := fmt.Sprintf("/repos/%s/issues/%d/comments?per_page=100&page=%d", rp, pr, page)
		if err := c.call(ctx, token, http.MethodGet, path, nil, &comments); err != nil {
			return err
		}
		for _, cm := range comments {
			if strings.HasPrefix(cm.Body, marker) {
				return c.call(ctx, token, http.MethodPatch,
					fmt.Sprintf("/repos/%s/issues/comments/%d", rp, cm.ID), map[string]string{"body": body}, nil)
			}
		}
		if len(comments) < 100 {
			break
		}
	}
	return c.call(ctx, token, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/comments", rp, pr),
		map[string]string{"body": body}, nil)
}
