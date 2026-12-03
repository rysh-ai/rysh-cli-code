// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// SC-E3: agents starting and supervising agents.

func agentPaneE3(id, kind, parent string) ansaPane {
	m := map[string]string{metaAgentNative: "1", metaAgentKind: kind}
	if parent != "" {
		m[metaAgentParent] = parent
	}
	return ansaPane{ID: id, Meta: m}
}

func TestAgentPanesAreNativeOrFleetOnly(t *testing.T) {
	panes := []ansaPane{
		agentPaneE3("a", "claude", ""),
		fleetPane("f"),
		{ID: "shell", Meta: map[string]string{}},
		{ID: "role-only", Meta: map[string]string{"fleet.agent": "claude"}},
	}
	var got []string
	for _, p := range ansaAgentPanes(panes) {
		got = append(got, p.ID)
	}
	if strings.Join(got, ",") != "a,f" {
		t.Fatalf("agent panes = %v", got)
	}
}

func TestKillAgentsStopsEveryAgentPaneCallerLast(t *testing.T) {
	withFastKill(t)
	tr := &fakeAnsaTransport{panes: []ansaPane{
		agentPaneE3("boss", "claude", ""),
		agentPaneE3("w1", "codex", "boss"),
		fleetPane("f1"),
		{ID: "shell", Meta: map[string]string{}},
	}, program: "claude"}
	r := &ansaRouter{tr: tr}
	out, refusal := r.KillAgents("boss")
	if refusal != nil {
		t.Fatalf("refusal: %s", refusal.Error)
	}
	if len(out) != 3 {
		t.Fatalf("outcomes = %d, want 3 (the plain shell is never a target)", len(out))
	}
	if out[len(out)-1].PaneID != "boss" {
		t.Errorf("the issuing pane must stop last: %+v", out)
	}
	for _, k := range tr.killed {
		if strings.HasPrefix(k, "shell ") {
			t.Errorf("a plain shell was signalled: %v", tr.killed)
		}
	}
	// No agent pane at all: nothing is killed, and it says so.
	tr2 := &fakeAnsaTransport{panes: []ansaPane{{ID: "shell", Meta: map[string]string{}}}}
	if _, refusal := (&ansaRouter{tr: tr2}).KillAgents(""); refusal == nil {
		t.Error("stop-all with no agent panes reported success")
	}
}

func TestAgentParentFromCaller(t *testing.T) {
	if p := nativeAgentParent("boss", "w1"); p != "boss" {
		t.Errorf("parent = %q", p)
	}
	if p := nativeAgentParent("w1", "w1"); p != "" {
		t.Errorf("an agent started in its caller's own pane has no parent: %q", p)
	}
	if p := nativeAgentParent("", "w1"); p != "" {
		t.Errorf("no caller, no parent: %q", p)
	}
}

func TestAgentLimits(t *testing.T) {
	panes := []ansaPane{agentPaneE3("boss", "claude", ""), agentPaneE3("w1", "claude", "boss"), agentPaneE3("w2", "claude", "boss")}
	if why := agentLimitRefusal(panes, "boss", "new", config.AgentLimits{}); why != "" {
		t.Errorf("no limits set, refused: %s", why)
	}
	if why := agentLimitRefusal(panes, "boss", "new", config.AgentLimits{MaxAgentPanes: 3}); !strings.Contains(why, "max_agent_panes") {
		t.Errorf("at max_agent_panes: %q", why)
	}
	if why := agentLimitRefusal(panes, "boss", "new", config.AgentLimits{MaxAgentPanes: 4}); why != "" {
		t.Errorf("under max_agent_panes: %q", why)
	}
	if why := agentLimitRefusal(panes, "boss", "new", config.AgentLimits{MaxChildren: 2}); !strings.Contains(why, "max_children") {
		t.Errorf("at max_children: %q", why)
	}
	if why := agentLimitRefusal(panes, "w1", "new", config.AgentLimits{MaxChildren: 2}); why != "" {
		t.Errorf("another parent's children counted: %q", why)
	}
	// Relaunching in a pane that is already an agent pane does not add one.
	if why := agentLimitRefusal(panes, "boss", "w1", config.AgentLimits{MaxAgentPanes: 3, MaxChildren: 2}); why != "" {
		t.Errorf("a relaunch in an existing agent pane was refused: %q", why)
	}
}

func TestAgentTree(t *testing.T) {
	panes := []ansaPane{agentPaneE3("boss", "claude", ""), agentPaneE3("w1", "codex", "boss"), {ID: "shell", Meta: map[string]string{}}}
	var out strings.Builder
	writeAgentTree(&out, panes, func(id string) (string, error) {
		if id == "w1" {
			return "codex", nil
		}
		return "", nil
	})
	s := out.String()
	for _, want := range []string{"boss", "w1", "codex", "running", "stopped", "parent boss (as reported by the caller)"} {
		if !strings.Contains(s, want) {
			t.Errorf("tree lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "shell") {
		t.Errorf("a plain shell is in the tree:\n%s", s)
	}
}
