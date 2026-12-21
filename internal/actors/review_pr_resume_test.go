// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// Design 139 part b (security-lead-rysh-code row 15851 N-5): the reviewer's
// conversation holds what the pull request said to it, so it comes back only
// through its own gated line (plan-first, reads held to the PR worktree, user
// settings only, no MCP servers, exec-clean), never through a plain resume.
// A pane restored from a snapshot or the manifest keeps its reviewer mark, and
// a pane that merely carries a recorded reviewer session id (a crafted
// snapshot, ##pane meta) is a reviewer all the same.

const rvOther = "0f8b7c1e-2a3d-4e5f-8a9b-0c1d2e3f4a5c"

// rvState records goodSID as the launch session of PR 7 at rpHead and makes
// its worktree; it returns the rysh dir and the state dir.
func rvState(t *testing.T) (string, string) {
	t.Helper()
	ryshDir := t.TempDir()
	state := filepath.Join(ryshDir, "review-prs", "state")
	if err := reviewPRRecordLaunch(state, 7, rpHead, goodSID); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ryshDir, "review-prs", "pr-7-"+rpHead[:12]), 0o700); err != nil {
		t.Fatal(err)
	}
	return ryshDir, state
}

// rvRestored is meta as a restore keeps it (restorableMeta).
func rvRestored(snap map[string]string) map[string]string {
	m := map[string]string{}
	for k, v := range snap {
		if ok, _ := restorableMeta(k, v); ok {
			m[k] = v
		}
	}
	return m
}

func rvPanes() []ansaPane {
	return []ansaPane{
		claudePane("marked", rvRestored(map[string]string{metaAgentNative: "1", metaAgentKind: "claude", metaClaudeSessionID: goodSID,
			metaAgentPlanFirst: "1", reviewMetaPR: "7@" + rpHead, metaAgentCwd: "/elsewhere", metaAgentArgs: "--dangerously-skip-permissions"})),
		claudePane("crafted", rvRestored(map[string]string{metaAgentNative: "1", metaAgentKind: "claude", metaClaudeSessionID: goodSID,
			metaAgentCwd: "/elsewhere"})),
		claudePane("plain", map[string]string{metaAgentNative: "1", metaAgentKind: "claude", metaClaudeSessionID: rvOther}),
	}
}

func TestRestoreKeepsTheReviewerMark(t *testing.T) {
	if ok, why := restorableMeta(reviewMetaPR, "7@"+rpHead); !ok {
		t.Errorf("a well-formed reviewer mark is dropped on restore: %s", why)
	}
	for _, bad := range []string{"", "7", "7@", "@" + rpHead, "x@" + rpHead, "0@" + rpHead, "-1@" + rpHead, "7@" + rpHead[:12], "7@" + strings.ToUpper(strings.Repeat("ab", 20)), "7@" + rpHead + "@" + rpHead} {
		if ok, _ := restorableMeta(reviewMetaPR, bad); ok {
			t.Errorf("reviewer mark %q is restored", bad)
		}
	}
}

func TestRestartResumesAReviewerOnlyBehindItsGate(t *testing.T) {
	withPlanFirstSettings(t, fakePlanFirstJSON)
	withManagedClaudeSettings(t)
	ryshDir, _ := rvState(t)
	wt := filepath.Join(ryshDir, "review-prs", "pr-7-"+rpHead[:12])
	d, _, _ := nativeResumePlanWith(rvPanes(), func(string) (string, error) { return "", nil }, func(string) bool { return true }, nil, nativeSandboxPolicy{RyshDir: ryshDir})
	got := map[string]string{}
	for _, x := range d {
		got[x.PaneID] = x.Command
	}
	for _, id := range []string{"marked", "crafted"} {
		c := got[id]
		for _, want := range []string{"--resume " + goodSID, "--permission-mode plan", " --setting-sources user ", " --strict-mcp-config", "--read-root", wt, " exec-clean --agent claude "} {
			if !strings.Contains(c, want) {
				t.Errorf("%s pane restart lacks %q:\n%s", id, want, c)
			}
		}
		for _, not := range []string{"/elsewhere", "skip-permissions", "--continue"} {
			if strings.Contains(c, not) {
				t.Errorf("%s pane restart has %q:\n%s", id, not, c)
			}
		}
	}
	if c := got["plain"]; !strings.Contains(c, "claude --resume "+rvOther) || strings.Contains(c, "--read-root") {
		t.Errorf("a plain pane restart changed:\n%s", c)
	}

	// No transcript, no worktree: the reviewer is not started at all.
	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}
	d, _, _ = nativeResumePlanWith(rvPanes()[:2], func(string) (string, error) { return "", nil }, func(string) bool { return true }, nil, nativeSandboxPolicy{RyshDir: ryshDir})
	for _, x := range d {
		if strings.Contains(x.Command, goodSID) || strings.Contains(x.Command, "claude --") {
			t.Errorf("%s: a reviewer without its worktree came back: %s", x.PaneID, x.Command)
		}
	}
	ryshDir2, _ := rvState(t)
	d, _, _ = nativeResumePlanWith(rvPanes()[:2], func(string) (string, error) { return "", nil }, func(string) bool { return false }, nil, nativeSandboxPolicy{RyshDir: ryshDir2})
	for _, x := range d {
		if strings.Contains(x.Command, goodSID) || strings.Contains(x.Command, "claude --") {
			t.Errorf("%s: a reviewer without its transcript started: %s", x.PaneID, x.Command)
		}
	}
}

func TestReviewerSessionIsNeverResumedUngated(t *testing.T) {
	prev := ansaKillVerifyPause
	ansaKillVerifyPause = time.Millisecond
	t.Cleanup(func() { ansaKillVerifyPause = prev })
	withPlanFirstSettings(t, fakePlanFirstJSON)
	withManagedClaudeSettings(t)
	prevExists := planFirstClaudeSessionExists
	planFirstClaudeSessionExists = func(string) bool { return true }
	t.Cleanup(func() { planFirstClaudeSessionExists = prevExists })
	ryshDir, state := rvState(t)

	// The router the workspace builds knows where reviewer launches are kept.
	w := &WorkspaceActor{cfg: config.Config{RyshDir: ryshDir}}
	if r := w.ansaRouterFor(); r.reviewState != state {
		t.Errorf("ansaRouterFor reviewState = %q, want %q", r.reviewState, state)
	}

	// The account restart leaves a reviewer running: killed, it could not come back.
	tr := &fakeAnsaTransport{program: "claude", panes: rvPanes()}
	var out strings.Builder
	claudeAccountRestartVia(&out, &ansaRouter{tr: tr, reviewState: state}, "caller", true)
	if strings.Join(tr.killed, ",") != "plain hard=false" || len(tr.delivered) != 1 || tr.delivered[0].PaneID != "plain" {
		t.Errorf("account restart killed %v, delivered %+v\n%s", tr.killed, tr.delivered, out.String())
	}

	// plan-first on, by the pane itself, restarts gated but not as a
	// reviewer; it is refused before anything changes. Refused AS A REVIEWER:
	// the fixture's /elsewhere is missing, so any other refusal would hide a
	// lost reviewer check.
	for _, p := range rvPanes()[:2] {
		tr := &fakeAnsaTransport{program: "claude", panes: []ansaPane{p}}
		m := &pfMeta{}
		out.Reset()
		err := planFirstCommandVia(&out, &ansaRouter{tr: tr, reviewState: state}, m.setMeta, func() string { return "2026-12-05T23:40:00Z" }, p.ID, []string{"plan-first", "on"})
		if err == nil || !strings.Contains(err.Error(), "pull request") || len(m.set) != 0 || len(tr.killed) != 0 || len(tr.delivered) != 0 {
			t.Errorf("plan-first on in the %s pane: err %v, meta %v, killed %v, delivered %d\n%s", p.ID, err, m.set, tr.killed, len(tr.delivered), out.String())
		}
	}

	// The fleet resume line itself refuses a marked pane, as a reviewer (not
	// on the missing directory).
	if line, err := ansaResumeLine(rvPanes()[0], nativeAgentClaude, goodSID); err == nil || !strings.Contains(err.Error(), "reviews a pull request") {
		t.Errorf("ansa resume of a reviewer pane = %q, err %v", line, err)
	}
}
