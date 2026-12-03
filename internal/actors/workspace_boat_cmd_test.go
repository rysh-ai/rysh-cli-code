// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

func TestParseBoatMove(t *testing.T) {
	for _, c := range []struct {
		args       []string
		pane, yes  string
		transcript bool
		bad        bool
	}{
		{nil, "", "", false, false},
		{[]string{"--yes=abc123def456"}, "", "abc123def456", false, false},
		{[]string{"p1", "--yes", "abc123def456", "--with-transcript"}, "p1", "abc123def456", true, false},
		{[]string{"--yes"}, "", "", false, true}, // consent needs the plan digest
		{[]string{"p1", "p2"}, "", "", false, true},
		{[]string{"--force"}, "", "", false, true},
	} {
		pane, yes, tr, err := parseBoatMove(c.args)
		if (err != nil) != c.bad || (!c.bad && (pane != c.pane || yes != c.yes || tr != c.transcript)) {
			t.Errorf("%v: pane=%q yes=%q transcript=%v err=%v", c.args, pane, yes, tr, err)
		}
	}
}

func TestBoatMoveInputs(t *testing.T) {
	snap := &domain.PaneSnapshot{Meta: map[string]string{metaAgentKind: "claude", metaClaudeSessionID: bpSID, metaAgentCwd: "/w/repo"}}
	kind, sid, cwd, err := boatMoveInputs(snap)
	if err != nil || kind != "claude" || sid != bpSID || cwd != "/w/repo" {
		t.Fatalf("%q %q %q %v", kind, sid, cwd, err)
	}
	if _, _, _, err := boatMoveInputs(&domain.PaneSnapshot{Meta: map[string]string{}}); err == nil {
		t.Error("a pane with no agent must be refused")
	}
	if _, _, _, err := boatMoveInputs(&domain.PaneSnapshot{Meta: map[string]string{metaAgentKind: "claude"}}); err == nil {
		t.Error("a pane with no session id must be refused")
	}
	if _, _, _, err := boatMoveInputs(nil); err == nil {
		t.Error("no pane must be refused")
	}
}

func TestBoatRateLine(t *testing.T) {
	if l := boatRateLine(2, nil); !strings.Contains(l, "2 unit(s)") || !strings.Contains(l, "billing is off") {
		t.Errorf("billing off: %q", l)
	}
	if l := boatRateLine(2, &hosted.Price{AmountMinor: 12, Currency: "usd"}); !strings.Contains(l, "0.12 USD per unit-hour") || !strings.Contains(l, "0.24 USD an hour") {
		t.Errorf("billing on: %q", l)
	}
}

// A `cd dir && claude` line never reaches a new prompt, so the pane's OSC 7
// report stays at the old directory: the move must send from the directory
// the agent runs in (claude files its session there), and with nothing
// readable it must refuse rather than send the daemon's own directory (11-20
// FL-1 dev e2e: the session dir was offered instead of the repository).
func TestBoatPaneCwdFollowsTheRunningAgent(t *testing.T) {
	repo, stale := t.TempDir(), t.TempDir()
	cmd := exec.Command(wintest.Program(t, "sleep", "sleep"), "30")
	cmd.Dir = repo
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	real := func(p string) string {
		r, err := filepath.EvalSymlinks(p)
		if err != nil {
			return p
		}
		return r
	}
	snap := &domain.PaneSnapshot{Program: "claude", ProgramPGID: cmd.Process.Pid, ShellCwd: stale,
		Meta: map[string]string{metaClaudeSessionID: bpSID}}
	if got := boatPaneCwd(snap); real(got) != real(repo) {
		t.Errorf("agent running in the repo, OSC 7 stale: got %q, want the repo", got)
	}
	if _, _, cwd, err := boatMoveInputs(snap); err != nil || real(cwd) != real(repo) {
		t.Errorf("boatMoveInputs: %q %v", cwd, err)
	}
	tab := &domain.TabSnapshot{ID: "t1", Title: "work", Lanes: []domain.LaneSnapshot{{ID: "l1", PaneGroups: []domain.PaneGroupSnapshot{{Panes: []domain.PaneSnapshot{
		{ID: "aaaaaaa1-0000-4000-8000-000000000001", Program: "claude", ProgramPGID: cmd.Process.Pid, ShellCwd: stale, Meta: map[string]string{metaClaudeSessionID: bpSID}},
	}}}}}}
	if in, err := boatFleetInputs(tab); err != nil || len(in) != 1 || real(in[0].Cwd) != real(repo) {
		t.Errorf("boatFleetInputs: %+v %v", in, err)
	}
	// Nothing readable: no directory, never the daemon's.
	wd, _ := os.Getwd()
	empty := &domain.PaneSnapshot{Meta: map[string]string{metaClaudeSessionID: bpSID}}
	if got := boatPaneCwd(empty); got != "" {
		t.Errorf("no pane directory readable: got %q (daemon dir %v), want none", got, got == wd)
	}
	if _, _, _, err := boatMoveInputs(empty); err == nil {
		t.Error("a pane with no readable directory must be refused")
	}
}
