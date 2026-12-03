// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// fakeShellPane answers on the pane's snapshot subject as a pane sitting at
// its shell prompt: the VT read is not interactive (no rows), the snapshot
// carries the output.
func fakeShellPane(t *testing.T, nc *nats.Conn, codecs *msg.CodecRegistry, pane, output string) {
	t.Helper()
	vtTag := codecs.TagOf(&msg.MsgGetPaneVT{})
	sub, err := nc.Subscribe(msg.T("pane", pane, "snapshot"), func(m *nats.Msg) {
		var env msg.NATSEnvelope
		if json.Unmarshal(m.Data, &env) != nil {
			return
		}
		re := &msg.RequestEnvelope{ReplyTo: env.ReplyTo, NC: nc, Codecs: codecs}
		if env.TypeTag == vtTag {
			_ = re.Reply(&msg.MsgPaneVTReply{PaneID: pane, Interactive: false})
			return
		}
		_ = re.Reply(&msg.MsgPaneSnapshotReply{Snapshot: domain.PaneSnapshot{ID: pane, Output: output}})
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	_ = nc.Flush()
}

// SCR-G (FL-1 dev e2e 11-20): `rysh screen` printed nothing for a pane at its
// shell prompt (every pane of a Boat guest, and locally too): the VT frame is
// empty when no program runs. It must show the pane's output instead, as the
// phone pane views already do (paneViewScreen).
func TestReadPaneScreenShowsAShellPanesOutput(t *testing.T) {
	nc := startInProcessNATS(t)
	codecs := msg.DefaultCodecRegistry()
	pub := msg.NewNATSPublisher(nc, codecs)
	const pane = "11111111-2222-4333-8444-555555555555"
	fakeShellPane(t, nc, codecs, pane, "$ echo screen-probe-1\nscreen-probe-1\n$ ")
	rows, err := ReadPaneScreen(pub, pane)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rows, "\n"); !strings.Contains(got, "screen-probe-1") {
		t.Fatalf("screen of a shell pane = %q, want its output", got)
	}
}

// fakeClaudePane answers the VT read as a pane running a program, with rows
// that still carry their SGR codes (ryshfan reads dim text from them).
func fakeClaudePane(t *testing.T, nc *nats.Conn, codecs *msg.CodecRegistry, pane string, rows []string) {
	t.Helper()
	sub, err := nc.Subscribe(msg.T("pane", pane, "snapshot"), func(m *nats.Msg) {
		var env msg.NATSEnvelope
		if json.Unmarshal(m.Data, &env) != nil {
			return
		}
		re := &msg.RequestEnvelope{ReplyTo: env.ReplyTo, NC: nc, Codecs: codecs}
		_ = re.Reply(&msg.MsgPaneVTReply{PaneID: pane, Interactive: true, Screen: rows})
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	_ = nc.Flush()
}

// token-compare finding 1: ryshfan read screens over an anonymous bus
// connection the daemon refuses. It moves to `rysh screen --json`, which needs
// to say whether the rows are a live program's VT grid (raw, with SGR) or a
// shell pane's output.
func TestReadPaneScreenVTReportsInteractive(t *testing.T) {
	nc := startInProcessNATS(t)
	codecs := msg.DefaultCodecRegistry()
	pub := msg.NewNATSPublisher(nc, codecs)
	const live, shell = "21111111-2222-4333-8444-555555555555", "31111111-2222-4333-8444-555555555555"
	dim := "\x1b[2msuggested\x1b[0m"
	fakeClaudePane(t, nc, codecs, live, []string{"top", dim})
	fakeShellPane(t, nc, codecs, shell, "$ ls\nfile\n$ ")

	rows, interactive, err := ReadPaneScreenVT(pub, live)
	if err != nil || !interactive || len(rows) != 2 || rows[1] != dim {
		t.Fatalf("live pane: rows=%q interactive=%v err=%v; want the raw VT rows and interactive", rows, interactive, err)
	}
	rows, interactive, err = ReadPaneScreenVT(pub, shell)
	if err != nil || interactive || !strings.Contains(strings.Join(rows, "\n"), "file") {
		t.Fatalf("shell pane: rows=%q interactive=%v err=%v; want its output, not interactive", rows, interactive, err)
	}
}
