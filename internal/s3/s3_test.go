package s3

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Examples from the AWS Signature Version 4 documentation and test suite.
func TestSignMatchesAWSExamples(t *testing.T) {
	sig := func(req *http.Request) string {
		_, s, _ := strings.Cut(req.Header.Get("Authorization"), "Signature=")
		return s
	}

	// SigV4 test suite: get-vanilla.
	req, _ := http.NewRequest("GET", "https://example.amazonaws.com/", nil)
	sign(req, emptySHA256, "AKIDEXAMPLE", "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", "us-east-1", "service",
		time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC))
	if got := sig(req); got != "5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31" {
		t.Errorf("get-vanilla signature = %s", got)
	}

	// S3 docs: GET object with a Range header.
	t0 := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
	req, _ = http.NewRequest("GET", "https://examplebucket.s3.amazonaws.com/test.txt", nil)
	req.Header.Set("Range", "bytes=0-9")
	sign(req, emptySHA256, "AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "us-east-1", "s3", t0)
	if got := sig(req); got != "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41" {
		t.Errorf("S3 GET signature = %s", got)
	}
	if !strings.Contains(req.Header.Get("Authorization"), "SignedHeaders=host;range;x-amz-content-sha256;x-amz-date,") {
		t.Errorf("signed headers: %s", req.Header.Get("Authorization"))
	}

	// S3 docs: PUT object with an escaped key and extra headers.
	req, _ = http.NewRequest("PUT", "https://examplebucket.s3.amazonaws.com/"+escapePath("test$file.text"), strings.NewReader("Welcome to Amazon S3."))
	req.Header.Set("Date", "Fri, 24 May 2013 00:00:00 GMT")
	req.Header.Set("X-Amz-Storage-Class", "REDUCED_REDUNDANCY")
	sign(req, "44ce7dd67c959e0d3524ffac1771dfbba87d2b6b4b4e99e42034a8b803f8b072",
		"AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "us-east-1", "s3", t0)
	if got := sig(req); got != "98ad721746da40c64f1a55b78f14c238d841ea1380cd77a1b5971af0ece108bd" {
		t.Errorf("S3 PUT signature = %s", got)
	}
}

// fakeS3 stores objects in memory and checks requests are signed.
type fakeS3 struct {
	mu   sync.Mutex
	objs map[string][]byte
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AK/") ||
		r.Header.Get("X-Amz-Content-Sha256") == "" {
		w.WriteHeader(403)
		io.WriteString(w, "<Error><Code>AccessDenied</Code><Message>unsigned</Message></Error>")
		return
	}
	switch r.Method {
	case "PUT":
		b, _ := io.ReadAll(r.Body)
		f.objs[r.URL.EscapedPath()] = b
	case "GET":
		b, ok := f.objs[r.URL.EscapedPath()]
		if !ok {
			w.WriteHeader(404)
			io.WriteString(w, "<Error><Code>NoSuchKey</Code><Message>gone</Message></Error>")
			return
		}
		w.Write(b)
	case "DELETE":
		delete(f.objs, r.URL.EscapedPath())
		w.WriteHeader(204)
	}
}

func TestClientRoundTrip(t *testing.T) {
	fs := &fakeS3{objs: map[string][]byte{}}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	c := &Client{Endpoint: srv.URL, Region: "auto", Bucket: "bkt", AccessKey: "AK", SecretKey: "SK", PathStyle: true}
	dir := t.TempDir()
	src := filepath.Join(dir, "a b.dump")
	os.WriteFile(src, []byte("backup bytes"), 0o600)

	ctx := context.Background()
	if err := c.Put(ctx, "parcel/db/a b.dump", src); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.objs["/bkt/parcel/db/a%20b.dump"]; !ok {
		t.Fatalf("stored keys: %v", fs.objs)
	}
	dst := filepath.Join(dir, "back")
	if err := c.Get(ctx, "parcel/db/a b.dump", dst); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "backup bytes" {
		t.Fatalf("got %q", b)
	}
	if err := c.Delete(ctx, "parcel/db/a b.dump"); err != nil {
		t.Fatal(err)
	}
	err := c.Get(ctx, "parcel/db/a b.dump", dst)
	if se, ok := err.(*Error); !ok || se.Status != 404 || se.Code != "NoSuchKey" {
		t.Fatalf("missing object: %v", err)
	}
	if err := c.Check(ctx, "parcel"); err != nil {
		t.Fatal(err)
	}
	bad := *c
	bad.AccessKey = "nope"
	if err := bad.Check(ctx, "parcel"); err == nil || !strings.Contains(err.Error(), "AccessDenied") {
		t.Fatalf("bad creds: %v", err)
	}
}

func TestVirtualHostedURL(t *testing.T) {
	c := &Client{Endpoint: "https://s3.eu-central-1.amazonaws.com", Bucket: "b"}
	u, _ := c.objectURL("x/y.dump")
	if u.String() != "https://b.s3.eu-central-1.amazonaws.com/x/y.dump" {
		t.Fatal(u)
	}
}
