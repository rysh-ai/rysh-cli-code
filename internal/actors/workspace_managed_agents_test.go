// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
)

// ORG-POLICY a, daemon half: managed.agents.allowed is enforced where an agent
// pane starts (##<kind>) and where a restore brings one back; a policy that
// does not load starts no agent.

func managedAgentsWorkspace(t *testing.T, orgBody string) *WorkspaceActor {
	t.Helper()
	org := filepath.Join(t.TempDir(), "org.yaml")
	if err := os.WriteFile(org, []byte(orgBody), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &WorkspaceActor{}
	w.policy = policy.Merge(policy.LoadOrg(org), policy.Load(t.TempDir()))
	return w
}

func TestNativeAgentStartRefusedByManagedAgentsAllowed(t *testing.T) {
	w := managedAgentsWorkspace(t, "managed:\n  agents:\n    allowed: [codex]\n")
	for _, kind := range []string{"claude", "cursor", "acp"} {
		var out strings.Builder
		err := w.handleNativeAgentCommand(&out, "p1", kind, nil)
		text := out.String()
		if err == nil || !strings.Contains(text, "workspace policy") || !strings.Contains(text, "codex") ||
			!strings.Contains(text, "nothing was started") {
			t.Errorf("##%s: err %v\n%s", kind, err, text)
		}
	}
	if why := w.managedAgentRefusal("codex"); why != "" {
		t.Errorf("codex is allowed, refusal %q", why)
	}
	// ##claude account starts no agent: the policy does not stand in its way.
	var out strings.Builder
	_ = w.handleNativeAgentCommand(&out, "p1", "claude", []string{"account"})
	if strings.Contains(out.String(), "workspace policy") {
		t.Errorf("##claude account was refused by agents.allowed:\n%s", out.String())
	}
}

func TestNativeAgentStartFailsClosedOnBadPolicy(t *testing.T) {
	w := managedAgentsWorkspace(t, "managed:\n  agents:\n    allowed: claude\n")
	var out strings.Builder
	if err := w.handleNativeAgentCommand(&out, "p1", "claude", nil); err == nil ||
		!strings.Contains(out.String(), "cannot read the workspace policy") {
		t.Fatalf("a policy that did not load let ##claude start: err %v\n%s", err, out.String())
	}
}

func TestNativeAgentStartUnmanagedAllowsAnyKind(t *testing.T) {
	w := managedAgentsWorkspace(t, "managed:\n  default_model: claude-sonnet-5-5\n")
	for _, kind := range []string{"claude", "codex", "cursor", "acp"} {
		if why := w.managedAgentRefusal(kind); why != "" {
			t.Errorf("%s refused with no agents.allowed: %q", kind, why)
		}
	}
	if why := (&WorkspaceActor{}).managedAgentRefusal("claude"); why != "" {
		t.Errorf("no policy at all refused claude: %q", why)
	}
}

func TestNativeResumeSkipsAnAgentThePolicyRefuses(t *testing.T) {
	pol := nativeSandboxPolicy{AgentRefusal: func(kind string) string {
		if kind == nativeAgentCodex {
			return ""
		}
		return "the workspace policy allows only: codex"
	}}
	for _, kind := range []string{nativeAgentClaude, nativeAgentACP} {
		p := ansaPane{ID: "pane-" + kind, Meta: map[string]string{metaAgentNative: "1", metaAgentKind: kind, metaAgentCwd: "/w"}}
		d, _, _ := nativeResumePlanWith([]ansaPane{p}, func(string) (string, error) { return "", nil }, func(string) bool { return true }, nil, pol)
		if len(d) != 1 || !strings.Contains(d[0].Command, "allows only: codex") || !strings.Contains(d[0].Command, "not started") {
			t.Errorf("%s restore: %+v", kind, d)
		}
	}
	p := ansaPane{ID: "pane-x", Meta: map[string]string{metaAgentNative: "1", metaAgentKind: nativeAgentCodex, metaAgentCwd: "/w"}}
	d, _, _ := nativeResumePlanWith([]ansaPane{p}, func(string) (string, error) { return "", nil }, func(string) bool { return true }, nil, pol)
	if len(d) != 1 || strings.Contains(d[0].Command, "not started") {
		t.Errorf("an allowed codex did not come back: %+v", d)
	}
}

func TestBoardAgentRefusedByManagedAgentsAllowed(t *testing.T) {
	w := managedAgentsWorkspace(t, "managed:\n  agents:\n    allowed: [codex]\n")
	var out strings.Builder
	if err := w.boardAgentUp(&out, "p1", "b1"); err == nil || !strings.Contains(out.String(), "allows only: codex") {
		t.Fatalf("board agent started under agents.allowed [codex]: err %v\n%s", err, out.String())
	}
}

// security-lead 15717 MED-1: every agent start is gated, not only ##<kind>.
// One test per path: ##pane new --claude, the bus launch every rysh-made
// claude goes through (chat tasks, crew, fleet, humanoids, board), and each
// restart over the ANSA router (##ansa resume, the claude account restart,
// plan-first). LOW: a workspace with no loaded policy reads it, never allows.

func refuseAllBut(allowed string) func(string) string {
	return func(kind string) string {
		if kind == allowed {
			return ""
		}
		return "the workspace policy allows only: " + allowed
	}
}

func TestPaneNewClaudeRefusedByManagedAgentsAllowed(t *testing.T) {
	w := managedAgentsWorkspace(t, "managed:\n  agents:\n    allowed: [codex]\n")
	var out strings.Builder
	w.handlePaneNewClaude(nil, &out, "p1", nil, false)
	if !strings.Contains(out.String(), "allows only: codex") || !strings.Contains(out.String(), "nothing was started") {
		t.Fatalf("##pane new --claude under agents.allowed [codex]:\n%s", out.String())
	}
}

func TestLaunchClaudeInPaneRefusedByManagedAgentsAllowed(t *testing.T) {
	for _, tc := range []struct {
		org      string
		wantExec bool
	}{
		{"managed:\n  agents:\n    allowed: [codex]\n", false},
		{"managed:\n  agents:\n    allowed: [claude]\n", true}, // control: the path does launch
	} {
		w, nc := newAnsaTestWorkspace(t)
		w.policy = managedAgentsWorkspace(t, tc.org).policy
		inbox := recordRawSubject(t, nc, msg.T("pane", "pD", "inbox"))
		w.handleLaunchClaudeInPane(&msg.MsgLaunchClaudeInPane{Alias: "pD", SessionID: "c0000000-0000-4000-8000-0000000000dd"})
		settle(t, nc)
		got := false
		for _, tag := range inbox.tags() {
			if tag == msg.TagPaneExecShell {
				got = true
			}
		}
		if got != tc.wantExec {
			t.Errorf("%q: claude launched = %v, want %v (tags %v)", tc.org, got, tc.wantExec, inbox.tags())
		}
	}
}

func TestAnsaResumeSkipsARefusedAgent(t *testing.T) {
	prev := ansaKillVerifyPause
	ansaKillVerifyPause = time.Millisecond
	t.Cleanup(func() { ansaKillVerifyPause = prev })
	const id = "c0000000-0000-4000-8000-0000000000ee"
	tr := &fakeAnsaTransport{panes: []ansaPane{claudePane(id, map[string]string{
		"fleet.role": "worker", "fleet.agent": "claude", metaAgentNative: "1", metaAgentKind: "claude"})}}
	var out strings.Builder
	_ = ansaResumeVia(&out, &ansaRouter{tr: tr, agentRefusal: refuseAllBut("codex")}, "")
	if len(tr.delivered) != 0 || !strings.Contains(out.String(), "allows only: codex") {
		t.Fatalf("##ansa resume restarted a refused claude: delivered %+v\n%s", tr.delivered, out.String())
	}
}

func TestClaudeAccountRestartRefusedByManagedAgentsAllowed(t *testing.T) {
	prev := ansaKillVerifyPause
	ansaKillVerifyPause = time.Millisecond
	t.Cleanup(func() { ansaKillVerifyPause = prev })
	const caller, worker = "c0000000-0000-4000-8000-000000000001", "c0000000-0000-4000-8000-000000000002"
	native := map[string]string{metaAgentNative: "1", metaAgentKind: "claude"}
	tr := &fakeAnsaTransport{program: "claude", panes: []ansaPane{claudePane(caller, native), claudePane(worker, native)}}
	var out strings.Builder
	claudeAccountRestartVia(&out, &ansaRouter{tr: tr, agentRefusal: refuseAllBut("codex")}, caller, true)
	if len(tr.delivered) != 0 || len(tr.interrupted) != 0 || !strings.Contains(out.String(), "allows only: codex") {
		t.Fatalf("the account restart stopped or started a refused claude: delivered %+v interrupted %v\n%s",
			tr.delivered, tr.interrupted, out.String())
	}
}

func TestPlanFirstRestartRefusedByManagedAgentsAllowed(t *testing.T) {
	prev := ansaKillVerifyPause
	ansaKillVerifyPause = time.Millisecond
	t.Cleanup(func() { ansaKillVerifyPause = prev })
	withPlanFirstSettings(t, fakePlanFirstJSON)
	withManagedClaudeSettings(t)
	tr := &fakeAnsaTransport{program: "claude", panes: []ansaPane{pfPane(nil)}}
	m := &pfMeta{}
	var out strings.Builder
	err := planFirstCommandVia(&out, &ansaRouter{tr: tr, agentRefusal: refuseAllBut("codex")}, m.setMeta,
		func() string { return "2026-12-05T21:00:00Z" }, pfTarget, []string{"plan-first", "on"})
	if err == nil || len(m.set) != 0 || len(tr.delivered) != 0 || len(tr.interrupted) != 0 ||
		!strings.Contains(out.String(), "allows only: codex") {
		t.Fatalf("plan-first restarted a refused claude: err %v meta %v delivered %+v\n%s", err, m.set, tr.delivered, out.String())
	}
}

func TestManagedAgentRefusalWithNoLoadedPolicyReadsIt(t *testing.T) {
	org := filepath.Join(t.TempDir(), "org.yaml")
	if err := os.WriteFile(org, []byte("managed:\n  agents:\n    allowed: [codex]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &WorkspaceActor{}
	w.cfg.RyshDir = t.TempDir()
	w.cfg.Policy.OrgFile = org
	if why := w.managedAgentRefusal("claude"); !strings.Contains(why, "allows only: codex") {
		t.Fatalf("a workspace with no loaded policy allowed claude: %q", why)
	}
	if w.ansaRouterFor().agentRefusal == nil {
		t.Fatal("the workspace router does not carry the agents.allowed check")
	}
}
