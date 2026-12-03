// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// E7-CORE plan-first, P3 (out/e7-core-plan-first-design.md §2.5): the gate is
// switched and lifted only by these commands, never from the gated pane
// itself, and a switch reaches a running agent only through a restart.

const (
	pfCaller = "c0000000-0000-4000-8000-0000000000aa"
	pfTarget = "c0000000-0000-4000-8000-0000000000bb"
)

type pfMeta struct{ set []string }

func (m *pfMeta) setMeta(pane, key, value string) error {
	m.set = append(m.set, pane+" "+key+"="+value)
	return nil
}

func pfRun(t *testing.T, tr *fakeAnsaTransport, caller string, args ...string) (string, *pfMeta, error) {
	t.Helper()
	prev := ansaKillVerifyPause
	ansaKillVerifyPause = time.Millisecond
	t.Cleanup(func() { ansaKillVerifyPause = prev })
	withPlanFirstSettings(t, fakePlanFirstJSON)
	withManagedClaudeSettings(t)
	if !pfNoTranscript {
		prevExists := planFirstClaudeSessionExists
		planFirstClaudeSessionExists = func(string) bool { return true }
		t.Cleanup(func() { planFirstClaudeSessionExists = prevExists })
	}
	m := &pfMeta{}
	var out strings.Builder
	err := planFirstCommandVia(&out, &ansaRouter{tr: tr}, m.setMeta, func() string { return "2026-11-22T17:40:00Z" }, caller, args)
	return out.String(), m, err
}

func pfPane(meta map[string]string) ansaPane {
	base := map[string]string{metaAgentNative: "1", metaAgentKind: "claude", metaClaudeSessionID: pfTarget}
	for k, v := range meta {
		base[k] = v
	}
	return claudePane(pfTarget, base)
}

func TestPlanFirstCmd_OnGatesAndRestartsGated(t *testing.T) {
	tr := &fakeAnsaTransport{program: "claude", panes: []ansaPane{pfPane(nil)}}
	out, m, err := pfRun(t, tr, pfTarget, "plan-first", "on") // a pane may gate itself
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Join(m.set, ";") != pfTarget+" "+metaAgentPlanFirst+"=1;"+pfTarget+" "+metaAgentPlanApproved+"=" {
		t.Fatalf("meta writes %v", m.set)
	}
	if len(tr.delivered) != 1 {
		t.Fatalf("want one resume line, got %+v\n%s", tr.delivered, out)
	}
	d := tr.delivered[0]
	if d.Mode != msg.AnsaModeShell || !strings.Contains(d.Text, "claude --resume "+pfTarget) ||
		!strings.Contains(d.Text, "--plan-first") || !strings.Contains(d.Text, "--permission-mode plan") {
		t.Fatalf("not a gated resume: %+v", d)
	}
}

func TestPlanFirstCmd_ApproveFromOutsideLiftsByRestart(t *testing.T) {
	tr := &fakeAnsaTransport{program: "claude", panes: []ansaPane{pfPane(map[string]string{metaAgentPlanFirst: "1"})}}
	out, m, err := pfRun(t, tr, pfCaller, "plan", "approve", pfTarget)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Join(m.set, ";") != pfTarget+" "+metaAgentPlanApproved+"=2026-11-22T17:40:00Z" {
		t.Fatalf("meta writes %v", m.set)
	}
	if len(tr.delivered) != 1 || strings.Contains(tr.delivered[0].Text, "--plan-first") ||
		!strings.Contains(tr.delivered[0].Text, "claude --resume "+pfTarget) {
		t.Fatalf("want one ungated resume: %+v\n%s", tr.delivered, out)
	}
}

func TestPlanFirstCmd_TheGatedPaneCannotLiftItsOwnGate(t *testing.T) {
	for _, args := range [][]string{{"plan", "approve", pfTarget}, {"plan-first", "off", pfTarget}, {"plan-first", "off"}} {
		tr := &fakeAnsaTransport{program: "claude", panes: []ansaPane{pfPane(map[string]string{metaAgentPlanFirst: "1"})}}
		out, m, err := pfRun(t, tr, pfTarget, args...)
		if err == nil || len(m.set) != 0 || len(tr.delivered) != 0 {
			t.Errorf("%v from the gated pane: err %v, meta %v, delivered %d\n%s", args, err, m.set, len(tr.delivered), out)
		}
	}
}

func TestPlanFirstCmd_RefusalsChangeNothing(t *testing.T) {
	cases := map[string]struct {
		pane ansaPane
		args []string
	}{
		"approve, no id":         {pfPane(map[string]string{metaAgentPlanFirst: "1"}), []string{"plan", "approve"}},
		"approve, not gated":     {pfPane(nil), []string{"plan", "approve", pfTarget}},
		"on, cursor":             {pfPane(map[string]string{metaAgentKind: "cursor"}), []string{"plan-first", "on", pfTarget}},
		"on, sandboxed":          {pfPane(map[string]string{metaAgentSandbox: "strict"}), []string{"plan-first", "on", pfTarget}},
		"on, bypass in its args": {pfPane(map[string]string{"agent.args": "--dangerously-skip-permissions"}), []string{"plan-first", "on", pfTarget}},
		"on, not an agent pane":  {claudePane(pfTarget, nil), []string{"plan-first", "on", pfTarget}},
		"unknown pane":           {pfPane(nil), []string{"plan-first", "on", "c0000000-0000-4000-8000-0000000000cc"}},
		"bad switch":             {pfPane(nil), []string{"plan-first", "maybe", pfTarget}},
	}
	for name, c := range cases {
		tr := &fakeAnsaTransport{program: "claude", panes: []ansaPane{c.pane}}
		out, m, err := pfRun(t, tr, pfCaller, c.args...)
		if err == nil || len(m.set) != 0 || len(tr.delivered) != 0 {
			t.Errorf("%s: err %v, meta %v, delivered %d\n%s", name, err, m.set, len(tr.delivered), out)
		}
	}
}

func TestPlanFirstCmd_NoSessionIDMeansNoRestart(t *testing.T) {
	p := pfPane(map[string]string{metaAgentKind: "codex", metaAgentPlanFirst: "1", "agent.args": ""})
	delete(p.Meta, metaClaudeSessionID)
	tr := &fakeAnsaTransport{program: "codex", panes: []ansaPane{p}}
	out, m, err := pfRun(t, tr, pfCaller, "plan", "approve", pfTarget)
	if err != nil || len(m.set) != 1 {
		t.Fatalf("approve must still be recorded: %v %v\n%s", err, m.set, out)
	}
	if len(tr.delivered) != 0 || len(tr.killed) != 0 || !strings.Contains(out, "not restarted") {
		t.Fatalf("no codex session id: nothing may be restarted (no --last guess): %+v\n%s", tr.delivered, out)
	}
}

func TestPlanFirstCmd_MetaWriteFailureStops(t *testing.T) {
	tr := &fakeAnsaTransport{program: "claude", panes: []ansaPane{pfPane(map[string]string{metaAgentPlanFirst: "1"})}}
	prev := ansaKillVerifyPause
	ansaKillVerifyPause = time.Millisecond
	t.Cleanup(func() { ansaKillVerifyPause = prev })
	var out strings.Builder
	err := planFirstCommandVia(&out, &ansaRouter{tr: tr}, func(string, string, string) error { return errors.New("bus down") },
		func() string { return "2026-11-22T17:40:00Z" }, pfCaller, []string{"plan", "approve", pfTarget})
	if err == nil || len(tr.delivered) != 0 || len(tr.killed) != 0 {
		t.Fatalf("a failed meta write must restart nothing: %v %+v", err, tr.delivered)
	}
}

// P4 found it on a real pane: Probe reports a claude it has not verified as
// "unverified:claude". That is a running claude, and it must be restarted into
// the gate. A program rysh cannot place is never read as "nothing running".
func TestPlanFirstCmd_UnverifiedClaudeIsRestarted(t *testing.T) {
	tr := &fakeAnsaTransport{program: "unverified:claude", panes: []ansaPane{pfPane(nil)}}
	out, _, err := pfRun(t, tr, pfCaller, "plan-first", "on", pfTarget)
	if err != nil || len(tr.delivered) != 1 || !strings.Contains(tr.delivered[0].Text, "--plan-first") {
		t.Fatalf("unverified claude not restarted gated: %v %+v\n%s", err, tr.delivered, out)
	}
	for _, prog := range []string{"vim", "node"} {
		tr := &fakeAnsaTransport{program: prog, panes: []ansaPane{pfPane(nil)}}
		out, _, _ := pfRun(t, tr, pfCaller, "plan-first", "on", pfTarget)
		if len(tr.delivered) != 0 || strings.Contains(out, "no claude is running") || !strings.Contains(out, "NOT gated") {
			t.Errorf("program %q: %+v\n%s", prog, tr.delivered, out)
		}
	}
	tr = &fakeAnsaTransport{program: "claude", probeErr: errors.New("nats: timeout"), panes: []ansaPane{pfPane(nil)}}
	if out, _, _ := pfRun(t, tr, pfCaller, "plan-first", "on", pfTarget); strings.Contains(out, "no claude is running") || !strings.Contains(out, "NOT gated") {
		t.Errorf("probe error read as nothing running:\n%s", out)
	}
}

var pfNoTranscript bool

// P4 found it on a real pane: a claude that never had a prompt has no
// transcript, `claude --resume` finds nothing and exits, and the typed line's
// fallback hides it. The restart then re-pins the same id, as the restore
// sweep does (nativeResumePlanWith), still gated.
func TestPlanFirstCmd_NoTranscriptRepinsTheSameID(t *testing.T) {
	prevExists := planFirstClaudeSessionExists
	planFirstClaudeSessionExists = func(string) bool { return false }
	pfNoTranscript = true
	t.Cleanup(func() { planFirstClaudeSessionExists = prevExists; pfNoTranscript = false })
	tr := &fakeAnsaTransport{program: "claude", panes: []ansaPane{pfPane(nil)}}
	out, _, err := pfRun(t, tr, pfCaller, "plan-first", "on", pfTarget)
	if err != nil || len(tr.delivered) != 1 {
		t.Fatalf("%v %+v\n%s", err, tr.delivered, out)
	}
	d := tr.delivered[0].Text
	if strings.Contains(d, "--resume") || !strings.Contains(d, "claude --session-id "+pfTarget) ||
		!strings.Contains(d, "--plan-first") || strings.Contains(d, claudeAutonomyFlag) {
		t.Fatalf("want a gated re-pin of the same id: %s", d)
	}
}
