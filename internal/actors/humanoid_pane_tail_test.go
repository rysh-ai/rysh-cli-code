// SPDX-License-Identifier: Apache-2.0

package actors

// N3a (sprint 0.2.18 row U1; security-lead's conditions at the 0.2.17 freeze,
// e20-v0217-s0-verdict.md): pane_tail relays the pinned pane's tail to the
// owner. The humanoid decides when the running turn may read it:
//   - off by default per humanoid (skill file `pane_tail: true` turns it on);
//   - only for a turn the owner's own pinned DM thread started;
//   - any unpinned prompt ends the grant at once (pane_send's pin may outlive
//     it, N1, because holding pane_send is the safe side; reading is not);
//   - every relay is audited, without content.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
)

func wantTail(t *testing.T, h *HumanoidActor, want, when string) {
	t.Helper()
	if got := h.currentTailGrant(); got != want {
		t.Fatalf("%s: tail grant = %q, want %q", when, got, want)
	}
}

func TestPaneTailGrantIsOffByDefault(t *testing.T) {
	h, pin := pinnedTurn(t) // paneTail not set
	wantPin(t, h, pin, "pinned turn")
	wantTail(t, h, "", "pane_tail not switched on for this humanoid")
}

func TestPaneTailGrantFollowsThePinnedOwnerTurn(t *testing.T) {
	h, _, llm := newPinAssistant(t)
	h.paneTail = true
	h.handleInboundMessage(remoteDM("owner-1", "chat-1", "/use builder"))
	h.handleInboundMessage(remoteDM("owner-1", "chat-1", "run the tests"))
	if p := promptsSent(t, llm); len(p) != 1 {
		t.Fatalf("want the pinned prompt sent, got %d", len(p))
	}
	pin := pinTestPanes[0].ID
	wantTail(t, h, pin, "the owner's pinned turn")
	runStatus(h, "run-c", "planning")
	runStatus(h, "run-c", "done")
	wantTail(t, h, "", "after the pinned run is done")
}

// pane_send's pin outlives an unpinned prompt until that prompt's run starts
// (N1, fail-closed for a write). A read must not: any unpinned prompt ends
// the tail grant before it reaches the executor.
func TestPaneTailGrantEndsAtOnceOnAnUnpinnedPrompt(t *testing.T) {
	for _, tc := range []struct {
		name string
		next func(h *HumanoidActor)
	}{
		{"a prompt typed in the pane", func(h *HumanoidActor) {
			deliver(h, &msg.MsgAgenticPrompt{Prompt: "check the build"})
		}},
		{"the owner's other, unpinned thread", func(h *HumanoidActor) {
			finishTurn(h)
			h.handleInboundMessage(remoteDM("owner-1", "chat-2", "what is on today?"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, _ := newPinAssistant(t)
			h.paneTail = true
			h.handleInboundMessage(remoteDM("owner-1", "chat-1", "/use builder"))
			h.handleInboundMessage(remoteDM("owner-1", "chat-1", "run the tests"))
			pin := pinTestPanes[0].ID
			wantTail(t, h, pin, "pinned turn")
			tc.next(h)
			wantPin(t, h, pin, "pane_send stays held (N1)")
			wantTail(t, h, "", "after an unpinned prompt")
		})
	}
}

// The grant is decided on the inbound that starts the turn: a 1:1 DM, on a
// channel with an owner allowlist, from an allowlisted sender.
func TestPaneTailOwnerTurnDecision(t *testing.T) {
	h, _, _ := newPinAssistant(t)
	if !h.paneTailOwnerTurn(remoteDM("owner-1", "chat-1", "x")) {
		t.Fatal("the owner's DM must qualify")
	}
	group := remoteDM("owner-1", "chat-1", "x")
	group.Metadata = map[string]string{"direct_message": "false", "chat_type": "group"}
	if h.paneTailOwnerTurn(group) {
		t.Error("a group message qualified")
	}
	if h.paneTailOwnerTurn(remoteDM("stranger-9", "chat-1", "x")) {
		t.Error("a sender off the allowlist qualified")
	}
	other := remoteDM("owner-1", "chat-1", "x")
	other.ChannelType = "email" // not configured: no owner allowlist
	if h.paneTailOwnerTurn(other) {
		t.Error("a channel without an owner allowlist qualified")
	}
}

func TestPinnedPromptNamesPaneTailOnlyWhenGranted(t *testing.T) {
	p := panePin{ID: "p-1", Name: "build"}
	if got := pinnedPrompt(p, "run the tests"); strings.Contains(got, "pane_tail") {
		t.Errorf("no grant, yet the prompt names pane_tail:\n%s", got)
	}
	got := pinnedPromptWithTail(p, "run the tests")
	for _, want := range []string{"pane_send", "pane_tail", "run the tests", `"build"`} {
		if !strings.Contains(got, want) {
			t.Errorf("granted prompt missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "pane_inspect") {
		t.Errorf("granted prompt names pane_inspect:\n%s", got)
	}
}

func TestPaneTailAuditLineCarriesNoContent(t *testing.T) {
	line := paneTailAuditLine("assistant", "telegram", tools.PaneTailAudit{
		PaneID: "a1b2c3d4e5f6", Lines: 20, Bytes: 812, Redacted: 2, Withheld: 1,
	})
	for _, want := range []string{"assistant", "telegram", "a1b2c3d4", "20 line", "2 redacted", "1 withheld"} {
		if !strings.Contains(line, want) {
			t.Errorf("audit line missing %q: %s", want, line)
		}
	}
}

func TestPaneTailSkillFileFieldDefaultsOff(t *testing.T) {
	dir := t.TempDir()
	parse := func(name, fm string) *humanoidDefinition {
		t.Helper()
		path := filepath.Join(dir, name+".md")
		if err := os.WriteFile(path, []byte("---\nname: "+name+"\n"+fm+"---\nbody\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		def, err := parseHumanoidFile(path, func(s string) string { return s })
		if err != nil {
			t.Fatal(err)
		}
		return def
	}
	on, off := parse("a", "pane_tail: true\n"), parse("b", "")
	if !on.PaneTail || off.PaneTail {
		t.Fatalf("pane_tail: true -> %v (want true); absent -> %v (want false)", on.PaneTail, off.PaneTail)
	}
}

// Every skill-file option survives a daemon restart: the KV record is written
// from the registry entry, so an option the entry drops is lost on restore.
// auto_approve was: a humanoid with `auto_approve: false` came back gated off
// (default true) after a restart.
func TestHumanoidOptionsSurviveARestart(t *testing.T) {
	no := false
	in := humanoidOpts{provider: "openai", model: "m-1", profile: "assistant", autoApprove: &no, paneTail: true}
	kv := &recordingKV{}
	r := &HumanoidRegistryActor{
		humanoids: map[string]*humanoidEntry{"a": newHumanoidEntry("a", "sp", nil, in, nil)},
		kvStore:   kv,
	}
	r.persistToKV()
	var entries map[string]humanoidKV
	if err := json.Unmarshal(kv.data["humanoids"], &entries); err != nil {
		t.Fatal(err)
	}
	got := entries["a"].opts()
	if got.provider != in.provider || got.model != in.model || got.profile != in.profile || got.paneTail != in.paneTail {
		t.Fatalf("restored options %+v, want %+v", got, in)
	}
	if got.autoApprove == nil || *got.autoApprove {
		t.Fatalf("auto_approve: false did not survive the restart (%v)", got.autoApprove)
	}
	h := &HumanoidActor{}
	got.applyTo(h)
	if h.autoApproveTools() || !h.paneTail || h.profile != "assistant" {
		t.Fatalf("restored actor: autoApprove=%v paneTail=%v profile=%q", h.autoApproveTools(), h.paneTail, h.profile)
	}
}
