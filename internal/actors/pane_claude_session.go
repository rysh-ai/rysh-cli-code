// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
	"github.com/rysh-ai/rysh-cli-code/internal/session"
)

// pane_claude_session.go — session-persist RC-2 (rr-order-193, 2026-11-12).
//
// `claude.session_id` is what a restart resumes, and it used to be written
// once, by whoever launched the claude. A claude moves to other sessions over
// a pane's life — a sprint reset, a relaunch typed by hand or by a script that
// does not stamp, a resumed or forked conversation — and the stamp went stale.
// On the v0.2.18 reload two roadmap panes came back as EMPTY claudes: their
// stamp named the pane id, nothing was filed under it, and the sweep started
// `claude --session-id <pane id>` instead of resuming the real conversation.
//
// So the pane follows its claude. Every running claude keeps a registry record
// at $CLAUDE_CONFIG_DIR|~/.claude/sessions/<pid>.json naming its current
// session; the pane already knows its foreground process group, whose leader
// is the claude. The record is accepted only for that pid AND that process's
// start time, so a record left behind by a dead process whose pid was reused
// cannot be adopted.

const (
	// metaClaudePrevSessionIDs keeps the ids a pane's claude moved away from,
	// newest last — the same key .rysh/bin/sprint-reset-worker writes.
	metaClaudePrevSessionIDs = "claude.prev_session_ids"
	claudePrevSessionsKept   = 10

	// claudeRecordStartSlack is how far the record's startedAt may be from
	// the kernel's start time of the process and still be that process's.
	claudeRecordStartSlack = 10 * time.Second
)

// claudeSessionChecksAfterStart: when a claude appears in the foreground, its
// record is read after these delays — claude writes it during startup.
var claudeSessionChecksAfterStart = []time.Duration{3 * time.Second, 15 * time.Second}

// paneClaudeSessionMsg asks the pane to re-read its claude's record. In-process
// only, like panePersistTickMsg.
type paneClaudeSessionMsg struct{}

// claudeSessionRecord is the part of claude's per-process record this reads.
type claudeSessionRecord struct {
	PID       int    `json:"pid"`
	SessionID string `json:"sessionId"`
	Cwd       string `json:"cwd"`
	StartedAt int64  `json:"startedAt"` // ms since the epoch
}

// claudeConfigHome is claude's own state directory, honouring the override the
// CLI reads (the same rule as claudeProjectsDir).
func claudeConfigHome() string {
	if dir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude")
}

// readClaudeSessionRecord reads the record claude keeps for pid and checks it
// is the record of the process running under that pid now. startMicros is the
// kernel's start time of pid (session.ProcessStart); haveStart false skips the
// time check where the platform cannot read it.
func readClaudeSessionRecord(home string, pid int, startMicros int64, haveStart bool) (claudeSessionRecord, bool) {
	var rec claudeSessionRecord
	if home == "" || pid <= 0 {
		return rec, false
	}
	data, err := os.ReadFile(filepath.Join(home, "sessions", strconv.Itoa(pid)+".json"))
	if err != nil || json.Unmarshal(data, &rec) != nil {
		return rec, false
	}
	rec.SessionID = strings.TrimSpace(rec.SessionID)
	if rec.PID != pid {
		return rec, false
	}
	// A uuid, so it can be neither a path nor a flag when it reaches a command line.
	if _, err := uuid.Parse(rec.SessionID); err != nil || strings.ContainsAny(rec.SessionID, `/\ `) {
		return rec, false
	}
	if haveStart && rec.StartedAt > 0 {
		diff := time.Duration(startMicros/1000-rec.StartedAt) * time.Millisecond
		if diff < -claudeRecordStartSlack || diff > claudeRecordStartSlack {
			return rec, false
		}
	}
	return rec, true
}

// isClaudeProgram reports whether a pane program name is a claude. An
// "unverified:" claude counts: the record check below is what establishes the
// session, and resumed claudes are listed that way (11-12 reload).
func isClaudeProgram(program string) bool {
	return program == nativeAgentClaude || program == unverifiedPrefix+nativeAgentClaude
}

// scheduleClaudeSessionChecks arms the reads that follow a claude appearing in
// the foreground. Called from the foreground watcher's goroutines, so it only
// posts to the mailbox.
func (p *PaneActor) scheduleClaudeSessionChecks() {
	send, _ := p.claudeCheckSend.Load().(func())
	if send == nil {
		return
	}
	for _, d := range claudeSessionChecksAfterStart {
		time.AfterFunc(d, send)
	}
}

// syncClaudeSession re-reads the foreground claude's record and follows it.
// Runs on the mailbox.
func (p *PaneActor) syncClaudeSession() {
	prog, _ := p.programAtomic.Load().(string)
	pgid := int(p.programPGID.Load())
	if pgid <= 0 || !isClaudeProgram(prog) {
		return
	}
	home := claudeConfigHome()
	if sbx := strings.TrimSpace(p.meta[metaAgentSandbox]); sbx != "" && sandbox.ValidName(sbx) {
		if dir := strings.TrimSpace(p.meta[metaAgentSandboxDir]); dir != "" {
			home = filepath.Join(sandbox.HomeDir(dir, sbx), ".claude")
		}
	}
	start, haveStart := session.ProcessStart(pgid)
	rec, ok := readClaudeSessionRecord(home, pgid, start, haveStart)
	if !ok {
		return
	}
	p.adoptClaudeSession(rec)
}

// adoptClaudeSession stamps the pane with the session its claude is in now.
func (p *PaneActor) adoptClaudeSession(rec claudeSessionRecord) {
	cur := strings.TrimSpace(p.meta[metaClaudeSessionID])
	stamped := strings.TrimSpace(p.meta[metaAgentNative]) != ""
	if stamped && rec.Cwd != "" && rec.Cwd != p.meta[metaAgentCwd] {
		// claude files a session under the directory it was started in, and
		// --resume finds it only from there: the resume sweep cds to agent.cwd.
		p.setMeta(metaAgentCwd, rec.Cwd)
	}
	if rec.SessionID == cur {
		return
	}
	if cur != "" {
		p.setMeta(metaClaudePrevSessionIDs, appendPrevSession(p.meta[metaClaudePrevSessionIDs], cur))
	}
	p.setMeta(metaClaudeSessionID, rec.SessionID)
	slog.Info("pane: claude moved to another session; stamp follows it", "pane", p.id, "session", rec.SessionID)
}

// appendPrevSession adds id to a comma list, newest last, without repeats, and
// keeps the last claudePrevSessionsKept.
func appendPrevSession(list, id string) string {
	var out []string
	for _, s := range strings.Split(list, ",") {
		if s = strings.TrimSpace(s); s != "" && s != id {
			out = append(out, s)
		}
	}
	out = append(out, id)
	if len(out) > claudePrevSessionsKept {
		out = out[len(out)-claudePrevSessionsKept:]
	}
	return strings.Join(out, ",")
}
