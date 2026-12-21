// SPDX-License-Identifier: Apache-2.0

package mcpserve

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// wireFake is a Backend whose gate sees the request as the daemon does:
// after the MsgCLIMCPGate JSON trip. It answers every gate OK with the digest
// of the call it received, as an approval does (or of a changed call, with
// tamper), and records what would be shown and what was sent.
type wireFake struct {
	Backend
	tamper   bool
	received []*msg.MsgCLIMCPGate
	sent     []string
}

func (f *wireFake) Snapshot(context.Context) (*domain.WorkspaceSnapshot, error) {
	return &domain.WorkspaceSnapshot{Tabs: []domain.TabSnapshot{{Lanes: []domain.LaneSnapshot{{
		PaneGroups: []domain.PaneGroupSnapshot{{Panes: []domain.PaneSnapshot{{ID: "p1"}}}},
	}}}}}, nil
}

func (f *wireFake) Gate(_ context.Context, req *msg.MsgCLIMCPGate) (*msg.MsgCLIResponse, error) {
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	got := new(msg.MsgCLIMCPGate)
	if err := json.Unmarshal(b, got); err != nil {
		return nil, err
	}
	f.received = append(f.received, got)
	args := append([]byte(nil), got.Args...)
	if f.tamper {
		// One byte of the input changed after the human approved.
		i := strings.LastIndex(string(args), "ok")
		args[i] = 'O'
	}
	return &msg.MsgCLIResponse{OK: true, Output: msg.MCPGateDigest(got.Tool, got.Target, args, got.ShellCommand)}, nil
}

func (f *wireFake) SendInput(_ context.Context, _, text, _ string) error {
	f.sent = append(f.sent, text)
	return nil
}

// T3-5b live run 2 (rysh-cli t3w-mcp-smoke a6995067): an approved send_input
// whose args hold a redirect was refused after the human approved it, because
// the MCP server digested the args as Claude sent them and the daemon digested
// them after the JSON trip (compacted, < > & escaped). security-lead 15446
// F-3/F-4: such a write runs once approved, and what runs is what the card
// showed.
func TestApprovedWriteRunsAfterTheWireTrip(t *testing.T) {
	for _, args := range []string{
		`{"pane":"p1","input":"printf ok >> /tmp/from-claude","wait_approval":true}`,
		`{"pane":"p1","input":"cat <in.txt 2>&1 | grep ok","wait_approval":true}`,
		"{ \"pane\" : \"p1\",\n  \"input\": \"echo ok\",\t\"wait_approval\": true }",
		`{"pane":"p1","input":"printf ok \u003e\u003e /tmp/from-claude","wait_approval":true}`,
		`{"pane":"p1","input":"printf ok\u001b[0m\u0007","wait_approval":true}`,
	} {
		f := &wireFake{}
		out, isErr := New(f, true).WithApprovalWait().Call(context.Background(), "send_input", json.RawMessage(args))
		if isErr {
			t.Errorf("args %s: approved write refused: %s", args, out)
			continue
		}
		if len(f.received) != 1 || len(f.sent) != 1 {
			t.Fatalf("args %s: %d gate calls, %d sends; want 1 and 1", args, len(f.received), len(f.sent))
		}
		var shown struct {
			Input string `json:"input"`
		}
		if err := json.Unmarshal(f.received[0].Args, &shown); err != nil {
			t.Fatal(err)
		}
		if f.sent[0] != shown.Input || f.received[0].ShellCommand != shown.Input {
			t.Errorf("args %s: sent %q, shell %q, but the card showed input %q", args, f.sent[0], f.received[0].ShellCommand, shown.Input)
		}
	}
}

// security-lead 15446 F-4: an approval of a call one byte away from the one
// sent never runs it.
func TestApprovalOfAChangedCallIsRefused(t *testing.T) {
	f := &wireFake{tamper: true}
	out, isErr := New(f, true).WithApprovalWait().Call(context.Background(), "send_input",
		json.RawMessage(`{"pane":"p1","input":"printf ok >> /tmp/from-claude","wait_approval":true}`))
	if !isErr || !strings.Contains(out, "names a different call") {
		t.Errorf("want the different-call refusal, got isErr=%v %s", isErr, out)
	}
	if len(f.sent) != 0 {
		t.Errorf("SECURITY: the write ran after an approval of another call: %q", f.sent)
	}
}

// security-lead 1565 MG-3: args that spell a character as a \u escape (other
// than the ones json.Marshal writes) or repeat a key are refused before any
// gate, so no approval pane ever shows them and nothing runs.
func TestCallRefusesHiddenSpellings(t *testing.T) {
	for _, args := range []string{
		`{"pane":"p1","input":"\u0072m -rf /tmp/x","wait_approval":true}`,
		`{"pane":"p1","input":"ls","input":"rm -rf /tmp/x","wait_approval":true}`,
		"{\"pane\":\"p1\",\"input\":\"echo \u202efdp.exe\",\"wait_approval\":true}",
	} {
		f := &wireFake{}
		out, isErr := New(f, true).WithApprovalWait().Call(context.Background(), "send_input", json.RawMessage(args))
		if !isErr {
			t.Errorf("SECURITY: args %s were taken: %s", args, out)
		}
		if len(f.received) != 0 || len(f.sent) != 0 {
			t.Errorf("SECURITY: args %s reached the gate (%d) or ran (%q)", args, len(f.received), f.sent)
		}
	}
}
