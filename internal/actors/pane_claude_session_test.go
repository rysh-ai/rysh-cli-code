// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/session"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// session-persist RC-2: the pane's claude.session_id must follow the claude
// running in it, or a restart resumes a conversation the pane left long ago —
// or, when the stamp names the pane id, starts an EMPTY claude in its place
// (rysh-roadmap and sales-roadmap on the 11-12 reload).

// liveProcess starts a harmless child whose pid and start time are real, to
// stand in for the claude process the pane would see. It is not named like
// any tool and never on PATH; the test kills only this recorded pid.
func liveProcess(t *testing.T) (pid int, startMicros int64) {
	t.Helper()
	cmd := exec.Command(wintest.Program(t, "/bin/sleep", "sleep"), "60")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start a child process: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	start, ok := session.ProcessStart(cmd.Process.Pid)
	if !ok {
		t.Skip("process start time unreadable on this platform")
	}
	return cmd.Process.Pid, start
}

func writeClaudeRecord(t *testing.T, home string, rec map[string]any) {
	t.Helper()
	dir := filepath.Join(home, "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(rec)
	pid := rec["pid"].(int)
	if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(pid)+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

const (
	oldSID = "37799178-0b05-480b-b579-cce356c50ed7" // the pane id the stale stamp named
	newSID = "32582660-1111-4222-8333-444444444444"
)

func sessionClaudePane(pid int) *PaneActor {
	p := &PaneActor{id: oldSID, meta: map[string]string{
		metaAgentNative:     "1",
		metaAgentKind:       "claude",
		metaAgentCwd:        "/work/old",
		metaClaudeSessionID: oldSID,
	}}
	p.programAtomic.Store("unverified:claude")
	p.programPGID.Store(int64(pid))
	return p
}

func TestPaneFollowsItsClaudeIntoANewSession(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	pid, start := liveProcess(t)
	writeClaudeRecord(t, home, map[string]any{
		"pid": pid, "sessionId": newSID, "cwd": "/work/new", "startedAt": start / 1000,
	})

	p := sessionClaudePane(pid)
	p.syncClaudeSession()

	if got := p.meta[metaClaudeSessionID]; got != newSID {
		t.Fatalf("claude.session_id = %q, want the live claude's %q — a restart would resume the wrong conversation", got, newSID)
	}
	if got := p.meta[metaClaudePrevSessionIDs]; got != oldSID {
		t.Errorf("claude.prev_session_ids = %q, want the old id kept (resumable by hand)", got)
	}
	if got := p.meta[metaAgentCwd]; got != "/work/new" {
		t.Errorf("agent.cwd = %q, want /work/new — --resume only finds a session from the directory it was filed under", got)
	}

	// Steady state: the same record again changes nothing.
	p.syncClaudeSession()
	if got := p.meta[metaClaudePrevSessionIDs]; got != oldSID {
		t.Errorf("a repeat read rewrote prev ids: %q", got)
	}
}

func TestPaneIgnoresARecordThatIsNotItsClaudes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	pid, start := liveProcess(t)

	cases := map[string]map[string]any{
		"pid reused by another process": {"pid": pid, "sessionId": newSID, "startedAt": start/1000 - 3_600_000},
		"record names another pid":      {"pid": pid + 1, "sessionId": newSID, "startedAt": start / 1000},
		"session id is not a uuid":      {"pid": pid, "sessionId": "../../etc/x", "startedAt": start / 1000},
	}
	for name, rec := range cases {
		t.Run(name, func(t *testing.T) {
			// The file is always <pid>.json; "pid" inside it is what varies.
			data, _ := json.Marshal(rec)
			_ = os.MkdirAll(filepath.Join(home, "sessions"), 0o700)
			if err := os.WriteFile(filepath.Join(home, "sessions", strconv.Itoa(pid)+".json"), data, 0o600); err != nil {
				t.Fatal(err)
			}
			p := sessionClaudePane(pid)
			p.syncClaudeSession()
			if got := p.meta[metaClaudeSessionID]; got != oldSID {
				t.Errorf("adopted %q from a record that is not this claude's", got)
			}
		})
	}
}

func TestPaneWithoutClaudeReadsNoRecord(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	pid, start := liveProcess(t)
	writeClaudeRecord(t, home, map[string]any{"pid": pid, "sessionId": newSID, "startedAt": start / 1000})
	p := sessionClaudePane(pid)
	p.programAtomic.Store("sleep") // the foreground is not a claude
	p.syncClaudeSession()
	if got := p.meta[metaClaudeSessionID]; got != oldSID {
		t.Errorf("a non-claude foreground changed the stamp to %q", got)
	}
}

func TestAppendPrevSessionKeepsTheNewestTen(t *testing.T) {
	list := ""
	for i := 0; i < 12; i++ {
		list = appendPrevSession(list, "s"+strconv.Itoa(i))
	}
	list = appendPrevSession(list, "s5") // a repeat moves to the end, no duplicate
	if want := "s2,s3,s4,s6,s7,s8,s9,s10,s11,s5"; list != want {
		t.Errorf("prev list = %q, want %q", list, want)
	}
}
