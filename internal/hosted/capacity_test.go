// SPDX-License-Identifier: Apache-2.0

package hosted

import (
	"net/http"
	"strings"
	"testing"
)

// BG go-live S4 (rr-order-181, boat-web): rysh-server answers 503 with a limited-preview
// message when no sandbox host has room (rysh-server boat-web-s4). The CLI shows that message
// (one wording source: the server) and only that one; any other 503 stays generic.
func TestFriendly503CapacityShowsServerMessage(t *testing.T) {
	msg := "rysh Sandboxes is in limited preview and has no room right now. Try again in a few minutes."
	e := friendly(http.StatusServiceUnavailable, msg)
	if e.Status != http.StatusServiceUnavailable || e.Msg != msg {
		t.Fatalf("got %d %q, want 503 %q", e.Status, e.Msg, msg)
	}
}

func TestFriendly503OtherStaysGeneric(t *testing.T) {
	for _, m := range []string{"", "upstream down", "secret-ish echo sk-ant-xyz"} {
		e := friendly(http.StatusServiceUnavailable, m)
		if e.Msg != "could not complete the request (HTTP 503)" {
			t.Fatalf("%q: got %q", m, e.Msg)
		}
	}
}

func TestFriendly503CapacityIsClipped(t *testing.T) {
	long := "rysh Sandboxes is in limited preview " + strings.Repeat("x", 500) + "\x1b[31m"
	e := friendly(http.StatusServiceUnavailable, long)
	if len(e.Msg) > 200 || strings.ContainsRune(e.Msg, 0x1b) {
		t.Fatalf("not clipped/cleaned: %d bytes %q", len(e.Msg), e.Msg)
	}
}
