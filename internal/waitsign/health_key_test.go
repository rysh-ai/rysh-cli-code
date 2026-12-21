// SPDX-License-Identifier: Apache-2.0

package waitsign

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

// 15808 MED-1: a call hash is keyed, so the live keys cannot be checked against
// a guessed call (such as Bash git status) by hashing it.
func TestHealthCallHashIsKeyed(t *testing.T) {
	defer func(k []byte) { healthKey = k }(healthKey)
	input := map[string]any{"file_path": "/x/SECRET-PATH"}
	ln := toolUse(1, "r1", "Read", input)
	raw, err := json.Marshal(input)
	if err != nil || !strings.Contains(ln, string(raw)) {
		t.Fatalf("test line does not carry the input bytes %s", raw) // keeps the unkeyed check below meaningful
	}
	plain := sha256.Sum256(append([]byte("Read\x00"), raw...))
	calls := func(key []byte) []string {
		healthKey = key
		p := NewParser()
		p.Feed(tail(userText(0, "go"), ln))
		return p.Health().Calls
	}
	a := calls(bytes.Repeat([]byte{1}, 32))
	if len(a) != 1 {
		t.Fatalf("calls = %q, want one", a)
	}
	if a[0] == hex.EncodeToString(plain[:8]) {
		t.Fatalf("call hash %s is the unkeyed sha256 of name and input", a[0])
	}
	if again := calls(bytes.Repeat([]byte{1}, 32)); len(again) != 1 || again[0] != a[0] {
		t.Fatalf("same key: %q then %q, want equal (a repeat must still match)", a, again)
	}
	if b := calls(bytes.Repeat([]byte{2}, 32)); len(b) != 1 || b[0] == a[0] {
		t.Fatalf("another key gave %q, want a different hash than %q", b, a)
	}
}

// The key is 32 random bytes, new each time.
func TestNewHealthKeyIsRandom(t *testing.T) {
	a, b := newHealthKey(), newHealthKey()
	if len(a) != 32 || len(b) != 32 || bytes.Equal(a, b) || bytes.Equal(a, make([]byte, 32)) {
		t.Fatalf("keys of %d and %d bytes, equal=%v", len(a), len(b), bytes.Equal(a, b))
	}
}
