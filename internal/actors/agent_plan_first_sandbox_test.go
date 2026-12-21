// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"
	"time"
)

// MC-1c (security-lead 5c3a1839 row 2174): a plan-first restart of a running claude with no transcript re-pins the
// same id with a plain claude line, with no sandbox and no read of the sandbox settings, while the resume branch
// (ansaResumeLine) refuses a pane with agent.sandbox. So ##pane plan-first off and ##pane plan approve brought a
// sandboxed claude back unsandboxed, and an unsandboxed one back under an org file that requires a sandbox. Both
// are refused before any meta write or input.

func pfNoTranscriptSeam(t *testing.T) {
	prevExists := planFirstClaudeSessionExists
	planFirstClaudeSessionExists = func(string) bool { return false }
	pfNoTranscript = true
	t.Cleanup(func() { planFirstClaudeSessionExists = prevExists; pfNoTranscript = false })
}

func TestPlanFirstManagedAgentsSandboxedPaneNoTranscriptNotRestartedPlain(t *testing.T) {
	pfNoTranscriptSeam(t)
	for _, args := range [][]string{
		{"plan-first", "off", pfTarget},
		{"plan", "approve", pfTarget},
	} {
		tr := &fakeAnsaTransport{program: "claude", panes: []ansaPane{pfPane(map[string]string{
			metaAgentSandbox: "default", metaAgentPlanFirst: "1",
		})}}
		out, m, err := pfRun(t, tr, pfCaller, args...)
		if err == nil || len(tr.delivered) != 0 || len(m.set) != 0 {
			t.Errorf("%v on a sandboxed claude with no transcript: err %v, delivered %+v, meta writes %v\n%s",
				args, err, tr.delivered, m.set, out)
		}
	}
}

func TestPlanFirstManagedAgentsSandboxRequiredNoTranscriptRefused(t *testing.T) {
	pfNoTranscriptSeam(t)
	w := managedAgentsWorkspace(t, "managed:\n  agents:\n    sandbox: required\n")
	w.cfg.RyshDir = t.TempDir()
	prev := ansaKillVerifyPause
	ansaKillVerifyPause = time.Millisecond
	t.Cleanup(func() { ansaKillVerifyPause = prev })
	withPlanFirstSettings(t, fakePlanFirstJSON)
	withManagedClaudeSettings(t)
	tr := &fakeAnsaTransport{program: "claude", panes: []ansaPane{pfPane(map[string]string{metaAgentPlanFirst: "1"})}}
	r := w.ansaRouterFor()
	r.tr = tr
	m := &pfMeta{}
	var out strings.Builder
	err := planFirstCommandVia(&out, r, m.setMeta, func() string { return "2026-12-10T11:20:00Z" }, pfCaller,
		[]string{"plan-first", "off", pfTarget})
	if err == nil || len(tr.delivered) != 0 || len(m.set) != 0 || !strings.Contains(out.String(), "managed.agents.sandbox") {
		t.Fatalf("plan-first off under managed.agents.sandbox: required: err %v, delivered %+v, meta writes %v\n%s",
			err, tr.delivered, m.set, out.String())
	}
}

// Control: an unsandboxed claude with no transcript and no sandbox required is still re-pinned.
func TestPlanFirstManagedAgentsNoSandboxNoTranscriptStillRepins(t *testing.T) {
	pfNoTranscriptSeam(t)
	tr := &fakeAnsaTransport{program: "claude", panes: []ansaPane{pfPane(map[string]string{metaAgentPlanFirst: "1"})}}
	out, _, err := pfRun(t, tr, pfCaller, "plan-first", "off", pfTarget)
	if err != nil || len(tr.delivered) != 1 || !strings.Contains(tr.delivered[0].Text, "claude --session-id "+pfTarget) {
		t.Fatalf("an unsandboxed claude was not re-pinned: %v %+v\n%s", err, tr.delivered, out)
	}
}
