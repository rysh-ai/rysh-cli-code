// SPDX-License-Identifier: Apache-2.0

package remoteserve

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/remote"
)

var _ remote.Querier = (*Backend)(nil)

// TL: the sandbox side answers a timeline query by running its own daemon's
// ##pane timeline --json on that pane, quietly (nothing echoed into it), with
// the client's since/limit checked and bounded — never anything else.
func TestTimelineQueryRunsThePaneTimelineQuietly(t *testing.T) {
	fs := newFakeSession()
	var got *msg.MsgCLIRyshCommand
	fs.replies[msg.T("ws", "inbox")] = func(m interface{}) interface{} {
		got, _ = m.(*msg.MsgCLIRyshCommand)
		return &msg.MsgCLIResponse{OK: true, Output: "\n" + `{"source":"claude","events":[],"next_since":9}` + "\n"}
	}
	b, err := New(fs)
	if err != nil {
		t.Fatal(err)
	}
	out, err := b.Query(remote.CapTimeline, "p1", json.RawMessage(`{"since":9,"limit":99999}`))
	if err != nil || string(out) != `{"source":"claude","events":[],"next_since":9}` {
		t.Fatalf("query = %s, %v", out, err)
	}
	if got == nil || got.PaneID != "p1" || !got.Quiet || got.Command != "pane timeline --pane p1 --json --since 9 --limit 2000" {
		t.Fatalf("daemon got %+v", got)
	}
	if _, err := b.Query(remote.CapTimeline, "p1", nil); err != nil || !strings.HasSuffix(got.Command, "--since 0 --limit 500") {
		t.Errorf("defaults: %v %q", err, got.Command)
	}
	for _, bad := range []string{`{"since":-1}`, `{"limit":-1}`, `not json`} {
		if _, err := b.Query(remote.CapTimeline, "p1", json.RawMessage(bad)); err == nil {
			t.Errorf("params %s accepted", bad)
		}
	}
	for _, pane := range []string{"", "p1 --pane other", "p1;x", "-x"} {
		if _, err := b.Query(remote.CapTimeline, pane, nil); err == nil {
			t.Errorf("pane %q accepted", pane)
		}
	}
	if _, err := b.Query("files", "p1", nil); err == nil {
		t.Error("an unknown kind accepted")
	}

	fs.replies[msg.T("ws", "inbox")] = func(interface{}) interface{} {
		return &msg.MsgCLIResponse{OK: false, Error: "unknown subcommand for ##pane: \"timeline\""}
	}
	if _, err := b.Query(remote.CapTimeline, "p1", nil); err == nil || !strings.Contains(err.Error(), "unknown subcommand") {
		t.Errorf("an older daemon's refusal: %v", err)
	}
	fs.replies[msg.T("ws", "inbox")] = func(interface{}) interface{} {
		return &msg.MsgCLIResponse{OK: true, Output: "[rysh] not json"}
	}
	if _, err := b.Query(remote.CapTimeline, "p1", nil); err == nil {
		t.Error("a non-JSON answer passed through")
	}
}
