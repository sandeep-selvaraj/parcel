package secrets

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func newBox(t *testing.T) *Box {
	t.Helper()
	k, err := GenerateKeyHex()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "master.key")
	if err := os.WriteFile(path, []byte(k+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := LoadKeyFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSealOpenRoundTrip(t *testing.T) {
	b := newBox(t)
	aad := []byte("env:p1:production:DATABASE_URL")
	sealed, err := b.Seal([]byte("postgres://secret"), aad)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("secret")) {
		t.Fatal("plaintext visible in ciphertext")
	}
	got, err := b.Open(sealed, aad)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "postgres://secret" {
		t.Fatalf("got %q", got)
	}
}

func TestOpenRejectsWrongAADKeyOrTampering(t *testing.T) {
	b := newBox(t)
	sealed, _ := b.Seal([]byte("v"), []byte("env:p1:production:A"))

	if _, err := b.Open(sealed, []byte("env:p1:production:B")); err == nil {
		t.Error("opened with a different aad")
	}
	if _, err := newBox(t).Open(sealed, []byte("env:p1:production:A")); err == nil {
		t.Error("opened with a different key")
	}
	sealed[len(sealed)-1] ^= 1
	if _, err := b.Open(sealed, []byte("env:p1:production:A")); err == nil {
		t.Error("opened tampered ciphertext")
	}
	if _, err := b.Open([]byte("short"), nil); err == nil {
		t.Error("opened truncated ciphertext")
	}
}

func TestLoadKeyFileErrors(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadKeyFile(filepath.Join(dir, "missing")); err == nil {
		t.Error("missing key file accepted")
	}
	bad := filepath.Join(dir, "bad")
	os.WriteFile(bad, []byte("abcd"), 0o600)
	if _, err := LoadKeyFile(bad); err == nil {
		t.Error("short key accepted")
	}
}
