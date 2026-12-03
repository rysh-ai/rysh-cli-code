// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"errors"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/upstream"
)

// SC-C4 part C (C4): the desktop names a pane; the workspace finds its share.
// A mirror pane names its share (and must be a share I mirror); a local pane
// belongs to one of my own shares.
func TestResolveSharePane(t *testing.T) {
	mirrored := []string{"s-m"}
	own := map[string]string{"p-local": "s-own"}
	for _, c := range []struct {
		pane  string
		share string
		mine  bool
		ok    bool
	}{
		{mirrorPaneID("s-m", "src-1"), "s-m", false, true},
		{mirrorPaneID("s-other", "src-1"), "", false, false},
		{"p-local", "s-own", true, true},
		{"p-unshared", "", false, false},
		{"", "", false, false},
	} {
		share, mine, ok := resolveSharePane(c.pane, mirrored, own)
		if share != c.share || mine != c.mine || ok != c.ok {
			t.Errorf("%q: %q %v %v, want %q %v %v", c.pane, share, mine, ok, c.share, c.mine, c.ok)
		}
	}
}

// The reply keeps the server's code and words.
func TestShareControlReply(t *testing.T) {
	if r := shareControlReply(upstream.ShareControlResult{ControllerUserID: "u-ada"}, nil); r.ControllerUserID != "u-ada" || r.Code != "" {
		t.Fatalf("ok reply = %+v", r)
	}
	r := shareControlReply(upstream.ShareControlResult{}, &upstream.ShareControlError{Status: 409, Message: "share control: view-only"})
	if r.Code != "conflict" || r.Error != "share control: view-only" {
		t.Fatalf("409 reply = %+v", r)
	}
	if r := shareControlReply(upstream.ShareControlResult{}, errors.New("offline")); r.Code != "error" || r.Error != "offline" {
		t.Fatalf("plain error = %+v", r)
	}
	var _ msg.MsgShareControlReply = r
}
