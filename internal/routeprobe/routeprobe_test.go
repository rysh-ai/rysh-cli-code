// SPDX-License-Identifier: Apache-2.0

package routeprobe

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"
)

// Design 119 SS-5, security-lead 1390 RK-1: a route key is 32 fresh random
// bytes per session share, held in memory only, and a new share gets a new
// one.
func TestNewKeyIsFreshPerShare(t *testing.T) {
	a, b := NewKey(), NewKey()
	if len(a) != KeySize || len(b) != KeySize {
		t.Fatalf("key sizes %d, %d, want %d", len(a), len(b), KeySize)
	}
	if bytes.Equal(a, b) {
		t.Fatal("two shares got the same route key")
	}
	if bytes.Equal(a, make([]byte, KeySize)) {
		t.Fatal("route key is all zero")
	}
}

// The tag is base64url(HMAC-SHA256(key, "rysh-route-probe/v1" || session id ||
// nonce)); a different key, session or nonce gives a different tag.
func TestTagIsTheDesignHMAC(t *testing.T) {
	key := bytes.Repeat([]byte{7}, KeySize)
	nonce := []byte("0123456789abcdef")
	m := hmac.New(sha256.New, key)
	m.Write([]byte("rysh-route-probe/v1"))
	m.Write([]byte("laptop"))
	m.Write(nonce)
	want := base64.RawURLEncoding.EncodeToString(m.Sum(nil))
	if got := Tag(key, "laptop", nonce); got != want {
		t.Fatalf("Tag = %q, want %q", got, want)
	}
	other := bytes.Repeat([]byte{8}, KeySize)
	for name, got := range map[string]string{
		"key":     Tag(other, "laptop", nonce),
		"session": Tag(key, "desktop", nonce),
		"nonce":   Tag(key, "laptop", []byte("fedcba9876543210")),
	} {
		if got == want {
			t.Errorf("another %s gave the same tag", name)
		}
	}
	if !Match(key, "laptop", nonce, want) || Match(key, "laptop", nonce, want[:len(want)-1]+"A") {
		t.Error("Match does not check the tag")
	}
}

// A nonce is exactly 16 bytes as unpadded base64url, 22 characters of that
// alphabet: no padding, no newline, no other length.
func TestParseNonce(t *testing.T) {
	good := base64.RawURLEncoding.EncodeToString([]byte("0123456789abcdef"))
	if n, err := ParseNonce(good); err != nil || string(n) != "0123456789abcdef" {
		t.Fatalf("ParseNonce(good) = %q, %v", n, err)
	}
	for _, bad := range []string{"", "abc",
		base64.RawURLEncoding.EncodeToString(make([]byte, 15)),
		base64.RawURLEncoding.EncodeToString(make([]byte, 17)),
		base64.URLEncoding.EncodeToString(make([]byte, 16)),
		base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0xff}, 16)),
		strings.Repeat("A", 21) + "\n", strings.Repeat("A", 22) + "\n", strings.Repeat("A", 21) + "B"} {
		if _, err := ParseNonce(bad); err == nil {
			t.Errorf("ParseNonce(%q) accepted", bad)
		}
	}
}
