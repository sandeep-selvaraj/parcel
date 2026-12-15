// Package s3 is a minimal client for S3-compatible object storage (AWS S3,
// Cloudflare R2, Backblaze B2, MinIO, Garage, Wasabi...): put, get and
// delete of whole objects, signed with AWS Signature Version 4.
package s3

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

// maxPut is S3's limit for a single PUT.
const maxPut = 5 << 30

// Client talks to one bucket.
type Client struct {
	// Endpoint is the service URL, e.g. https://s3.us-east-1.amazonaws.com
	// or https://<account>.r2.cloudflarestorage.com.
	Endpoint  string
	Region    string // "auto" works for R2; AWS needs the bucket's region
	Bucket    string
	AccessKey string
	SecretKey string
	// PathStyle puts the bucket in the path (endpoint/bucket/key) rather
	// than the hostname; most S3-compatible services need it.
	PathStyle bool
	HTTP      *http.Client
	// Now is swappable for tests.
	Now func() time.Time
}

// Error is a non-2xx S3 response.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("s3: %d %s: %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("s3: HTTP %d", e.Status)
}

func (c *Client) objectURL(key string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSuffix(c.Endpoint, "/"))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid S3 endpoint %q", c.Endpoint)
	}
	key = strings.TrimPrefix(key, "/")
	if c.PathStyle {
		u.Path += "/" + c.Bucket + "/" + key
	} else {
		u.Host = c.Bucket + "." + u.Host
		u.Path += "/" + key
	}
	u.RawPath = escapePath(u.Path)
	return u, nil
}

// Put uploads file as key.
func (c *Client) Put(ctx context.Context, key, file string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() > maxPut {
		return fmt.Errorf("%s is larger than 5 GiB, the single-upload limit", file)
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	u, err := c.objectURL(key)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u.String(), f)
	if err != nil {
		return err
	}
	req.ContentLength = st.Size()
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.do(req, hex.EncodeToString(h.Sum(nil)))
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// Get downloads key to dst (written atomically).
func (c *Client) Get(ctx context.Context, key, dst string) error {
	u, err := c.objectURL(key)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	resp, err := c.do(req, emptySHA256)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	tmp := dst + ".part"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

// Delete removes key. Deleting a missing key is not an error.
func (c *Client) Delete(ctx context.Context, key string) error {
	u, err := c.objectURL(key)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u.String(), nil)
	if err != nil {
		return err
	}
	resp, err := c.do(req, emptySHA256)
	var se *Error
	if errors.As(err, &se) && se.Status == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// Check verifies the credentials and bucket by writing, reading and
// deleting a small object.
func (c *Client) Check(ctx context.Context, prefix string) error {
	dir, err := os.MkdirTemp("", "parcel-s3check")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	src := dir + "/probe"
	if err := os.WriteFile(src, []byte("parcel s3 check\n"), 0o600); err != nil {
		return err
	}
	key := strings.TrimSuffix(prefix, "/") + "/.parcel-check"
	if err := c.Put(ctx, key, src); err != nil {
		return fmt.Errorf("upload: %w", err)
	}
	if err := c.Get(ctx, key, dir+"/back"); err != nil {
		return fmt.Errorf("download: %w", err)
	}
	if err := c.Delete(ctx, key); err != nil {
		return fmt.Errorf("delete: %w", err)
	}
	return nil
}

func (c *Client) do(req *http.Request, payloadHash string) (*http.Response, error) {
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	sign(req, payloadHash, c.AccessKey, c.SecretKey, c.Region, "s3", now().UTC())
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Minute}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 300 {
		return resp, nil
	}
	defer resp.Body.Close()
	e := &Error{Status: resp.StatusCode}
	var x struct {
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
	}
	if raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10)); xml.Unmarshal(raw, &x) == nil {
		e.Code, e.Message = x.Code, x.Message
	}
	return nil, e
}

// ---- Signature Version 4 ----

const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// sign adds SigV4 headers (x-amz-date, x-amz-content-sha256,
// Authorization) to req, signing all headers present plus host.
func sign(req *http.Request, payloadHash, accessKey, secretKey, region, service string, t time.Time) {
	amzDate := t.Format("20060102T150405Z")
	day := t.Format("20060102")
	req.Header.Set("X-Amz-Date", amzDate)
	if service == "s3" {
		req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	}

	host := req.Host
	if host == "" {
		host = req.URL.Host
	}
	headers := map[string]string{"host": host}
	for k, vs := range req.Header {
		lk := strings.ToLower(k)
		if lk == "authorization" || lk == "user-agent" {
			continue
		}
		vals := make([]string, len(vs))
		for i, v := range vs {
			vals[i] = strings.Join(strings.Fields(v), " ")
		}
		headers[lk] = strings.Join(vals, ",")
	}
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	sort.Strings(names)
	var canonHeaders strings.Builder
	for _, k := range names {
		canonHeaders.WriteString(k + ":" + headers[k] + "\n")
	}
	signed := strings.Join(names, ";")

	canonical := strings.Join([]string{
		req.Method,
		canonicalPath(req.URL),
		canonicalQuery(req.URL.Query()),
		canonHeaders.String(),
		signed,
		payloadHash,
	}, "\n")
	scope := day + "/" + region + "/" + service + "/aws4_request"
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hexSHA256([]byte(canonical))

	key := hmacSHA256([]byte("AWS4"+secretKey), day)
	key = hmacSHA256(key, region)
	key = hmacSHA256(key, service)
	key = hmacSHA256(key, "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(key, toSign))

	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+accessKey+"/"+scope+
		", SignedHeaders="+signed+", Signature="+sig)
}

func canonicalPath(u *url.URL) string {
	p := u.EscapedPath()
	if p == "" {
		return "/"
	}
	return p
}

func canonicalQuery(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vs := append([]string(nil), q[k]...)
		sort.Strings(vs)
		for _, v := range vs {
			parts = append(parts, uriEncode(k, true)+"="+uriEncode(v, true))
		}
	}
	return strings.Join(parts, "&")
}

// escapePath URI-encodes each path segment the way SigV4 expects.
func escapePath(p string) string { return uriEncode(p, false) }

// uriEncode encodes everything except unreserved characters (and "/"
// unless encodeSlash).
func uriEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9',
			c == '-', c == '_', c == '.', c == '~':
			b.WriteByte(c)
		case c == '/' && !encodeSlash:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func hexSHA256(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}
