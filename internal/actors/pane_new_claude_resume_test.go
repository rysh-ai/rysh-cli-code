// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// FL1-3 (boat-api + session-persist, AUTO-APPROVED rule 0k 11-20): a Boat
// sandbox's agent start is `##pane new --claude --session-id <sid> [--resume]
// --cwd <dir>`. After a sandbox stop -> resume the guest daemon restarts and
// its restore sweep brings back only panes carrying the native-agent stamp.
// So an explicit --session-id launch stamps it (agent.native, agent.kind,
// agent.cwd = --cwd, claude.session_id); a plain `##pane new --claude` stays
// the human's to bring back (no stamp), as before.
func TestPaneNewClaudeWithASessionIDIsResumable(t *testing.T) {
	const sid = "0f8b7c1e-2a3d-4e5f-8a9b-0c1d2e3f4a5b"
	m := paneNewClaudeLaunch("pane-a", sid, "", paneNewClaudeOptions{SessionID: sid, Resume: true, Cwd: "/home/user/work"})
	if !m.Native {
		t.Fatal("an explicit --session-id launch is not native: the restore sweep would not bring it back")
	}
	if plain := paneNewClaudeLaunch("pane-b", "11111111-2222-4333-8444-555555555555", "", paneNewClaudeOptions{}); plain.Native {
		t.Fatal("a plain ##pane new --claude became native (it stays the human's to bring back)")
	}
	// The stamp's directory is --cwd: the shell only cds there in the typed
	// line, so the pane's own directory (OSC 7) is still the old one.
	stale := &domain.PaneSnapshot{ShellCwd: "/home/user"}
	if got := launchStampCwd("/home/user/work", stale); got != "/home/user/work" {
		t.Fatalf("agent.cwd = %q, want --cwd", got)
	}
	if got := launchStampCwd("", stale); got != "/home/user" {
		t.Fatalf("no --cwd: agent.cwd = %q, want the pane's directory", got)
	}
	meta := map[string]string{}
	for _, kv := range nativeAgentMeta(nativeAgentClaude, "/home/user/work", "", sid, false, "") {
		meta[kv[0]] = kv[1]
	}
	if !resumableAgentPane(bpAgentPane("a", meta)) {
		t.Fatal("a pane stamped from that launch is not resumable after a restart")
	}
}

// SR-1 (security-lead ledger 426): the restore sweep builds 'claude --resume
// <id>' from pane meta, which a restored snapshot can set; only a uuid-shaped
// id reaches the line, anything else gets the fixed refusal (SP-1, ledger 319).
func TestRestoreSweepResumesOnlyAUUIDSessionID(t *testing.T) {
	for _, bad := range []string{"x; rm -rf ~", "../../etc", "0f8b7c1e-2a3d-4e5f-8a9b-0c1d2e3f4a5b; id", "$(id)"} {
		cmd := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentClaude, SessionID: bad, Resume: true})
		if strings.Contains(cmd, "--resume") || cmd != agentSessionIDRefusalCmd() {
			t.Errorf("session id %q gave %q, want the fixed refusal", bad, cmd)
		}
	}
	good := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentClaude, SessionID: "0f8b7c1e-2a3d-4e5f-8a9b-0c1d2e3f4a5b", Resume: true})
	if !strings.Contains(good, "--resume 0f8b7c1e-2a3d-4e5f-8a9b-0c1d2e3f4a5b") {
		t.Errorf("a uuid session id did not resume: %q", good)
	}
}
