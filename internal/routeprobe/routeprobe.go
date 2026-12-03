// SPDX-License-Identifier: Apache-2.0

package routeprobe

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
)

// KeySize is a route key's length in bytes.
const KeySize = 32

// NonceSize is a client nonce's length in bytes; as unpadded base64url it is
// nonceChars characters.
const (
	NonceSize  = 16
	nonceChars = 22
)

// tagDomain separates the probe tag from any other use of an HMAC key.
const tagDomain = "rysh-route-probe/v1"

// NewKey returns a fresh route key from crypto/rand. It is the probe's HMAC
// key only (security-lead 1390 RK-1): never a login, token or pairing secret,
// never written to disk, and a new share gets a new one.
func NewKey() []byte {
	k := make([]byte, KeySize)
	if _, err := rand.Read(k); err != nil {
		panic("routeprobe: crypto/rand: " + err.Error()) // rand.Read does not fail on supported platforms
	}
	return k
}

// Tag is base64url(HMAC-SHA256(key, "rysh-route-probe/v1" || sessionID ||
// nonce)). The nonce has a fixed length and comes last, so the session id
// and the nonce cannot be shifted into each other.
func Tag(key []byte, sessionID string, nonce []byte) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(tagDomain))
	m.Write([]byte(sessionID))
	m.Write(nonce)
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// Match reports, in constant time, whether tag is Tag(key, sessionID, nonce).
func Match(key []byte, sessionID string, nonce []byte, tag string) bool {
	return hmac.Equal([]byte(Tag(key, sessionID, nonce)), []byte(tag))
}

var errNonce = errors.New("n must be 16 random bytes, base64url without padding")

// ParseNonce decodes a client nonce: exactly 22 characters of the base64url
// alphabet (the decoder alone would skip a newline) that decode strictly to
// 16 bytes.
func ParseNonce(s string) ([]byte, error) {
	if len(s) != nonceChars {
		return nil, errNonce
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-' || c == '_') {
			return nil, errNonce
		}
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil || len(b) != NonceSize {
		return nil, errNonce
	}
	return b, nil
}
