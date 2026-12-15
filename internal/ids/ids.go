// Package ids generates short, URL- and DNS-safe random identifiers.
package ids

import (
	"crypto/rand"
	"encoding/base32"
	"strings"
)

var enc = base32.NewEncoding("0123456789abcdefghjkmnpqrstvwxyz").WithPadding(base32.NoPadding)

// New returns prefix + "_" + 16 lowercase base32 characters (80 bits).
func New(prefix string) string {
	return prefix + "_" + Random(10)
}

// Random returns n random bytes encoded as lowercase Crockford-style base32.
func Random(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return strings.ToLower(enc.EncodeToString(b))
}

// Short returns the random part of an ID, truncated to 8 characters, for
// use in container and host names.
func Short(id string) string {
	if i := strings.IndexByte(id, '_'); i >= 0 {
		id = id[i+1:]
	}
	if len(id) > 8 {
		id = id[:8]
	}
	return id
}
