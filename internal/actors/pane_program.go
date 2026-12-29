// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// Foreground-program tracking: what is running in a pane right now, and an
// announcement when that changes.
//
// The pane already had to notice foreground changes for the governance proxy
// (noteForegroundProgram). What it did not do was tell anyone. Every supervisor
// outside the daemon was therefore left inferring "is this pane busy?" from the
// pane's rendered screen — matching a TUI's own footer text, which is a string
// in somebody else's UI and changes without warning.
//
// So record the program on the pane, and publish the transition.

// foregroundPollEvery is how often a pane re-checks what is in its foreground
// when nothing is being printed.
//
// A poll is needed because the read loop only looks at the foreground when the
// PTY produces BYTES, and the programs a supervisor most wants to track are
// quiet ones: a build, a test run, a sleep. Without this, `##pane list` showed
// nothing running for a pane that was running something for a minute, and only
// noticed when the program finally printed. TIOCGPGRP is a cheap ioctl, so
// twice a second per pane costs nothing measurable.
const foregroundPollEvery = 500 * time.Millisecond

// watchForeground polls the pane's foreground process group until stop closes
// (which rawReadLoop does when the PTY goes away).
func (p *PaneActor) watchForeground(ptyFile paneTerm, stop <-chan struct{}) {
	ticker := time.NewTicker(foregroundPollEvery)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			// The PTY is gone, so nothing is in the foreground any more. Say so
			// rather than leaving a dead pane reporting a live program.
			p.syncForegroundProgram(-1)
			return
		case <-ticker.C:
			p.syncForegroundProgram(foregroundPgrp(ptyFile))
		}
	}
}

// noteForegroundChange is called from rawReadLoop when the PTY's foreground
// process group changes, which is the fastest signal available for a program
// that prints.
func (p *PaneActor) noteForegroundChange(pgid int) {
	// The proxy's own per-run observation window (design 022 §4.4) is reset
	// from the same signal, and was here first.
	p.noteForegroundProgram(pgid)
	p.syncForegroundProgram(pgid)
}

// syncForegroundProgram records the pane's foreground program and announces any
// transition. Two goroutines reach it — the read loop and the poller — so the
// compare-and-set is under a mutex: with a bare atomic they could interleave
// between the load and the store and publish the same transition twice, or drop
// one entirely.
func (p *PaneActor) syncForegroundProgram(pgid int) {
	comm := ""
	if pgid > 0 && (p.shellPgid <= 0 || pgid != p.shellPgid) {
		comm = processName(pgid)
	}

	p.programMu.Lock()
	program := p.programNameLocked(pgid, comm)
	perm := ""
	if program != "" {
		perm = p.programIdent.perm
	}
	prevPerm, _ := p.programPerm.Load().(string)
	p.programPerm.Store(perm)
	// The pgid is refreshed even when the NAME is unchanged: a claude that
	// restarts in place keeps its name and gets a new pid, and a stale pgid
	// points the courier at a dead inbox socket.
	if program == "" {
		p.programPGID.Store(0)
	} else {
		p.programPGID.Store(int64(pgid))
	}
	prev, _ := p.programAtomic.Load().(string)
	if program == prev {
		p.programMu.Unlock()
		if perm != prevPerm {
			// The same agent restarted in place with other flags.
			p.noteProgramLayoutDirty()
		}
		return
	}
	p.programAtomic.Store(program)
	events := foregroundEvents(prev, program)
	p.programMu.Unlock()

	if isClaudeProgram(program) {
		p.scheduleClaudeSessionChecks()
	}
	if isClaudeProgram(prev) && !isClaudeProgram(program) {
		// SH-1 C2e: the claude whose hook raised the prompt is gone.
		if send, ok := p.hookClearSend.Load().(func()); ok && send != nil {
			send()
		}
	}

	for _, ev := range events {
		p.publishProcessEvent(ev.event, ev.program, pgid)
	}
	p.noteProgramEvents(events)
	p.noteProgramLayoutDirty()
}

// programDirtyAfter is how long a program change waits before its
// ws.layoutDirty. The first change starts the timer and the signal fires
// programDirtyAfter later; changes inside that window ride on it, so a burst
// (a loop of short commands) is at most one signal per programDirtyAfter, and
// the snapshot read on the signal carries the state at that moment.
const programDirtyAfter = 200 * time.Millisecond

// noteProgramLayoutDirty tells snapshot-driven clients that the pane's program
// changed. The layout snapshot carries Program, and ?stream=1 clients (the
// desktop app, the SH-1 share relay, which steers only agent panes) re-read it
// only on ws.layoutDirty; pane.<id>.process alone never reached them.
func (p *PaneActor) noteProgramLayoutDirty() {
	if p.pub == nil || !p.programDirtyPending.CompareAndSwap(false, true) {
		return
	}
	time.AfterFunc(programDirtyAfter, func() {
		p.programDirtyPending.Store(false)
		p.notifyLayoutDirty()
	})
}

// programIdent is one identification: the program at pgid whose kernel name
// was comm is called name.
type programIdent struct {
	pgid       int
	comm, name string
	// perm is argvPermissionMode of an agent CLI's argv (SH-1 C2d), else "".
	perm string
}

// programNameLocked names the foreground program the way strict mode does
// (foregroundCLI), so the native-installer claude, whose kernel name is its
// version (F-15), is "claude" in `##pane list` and in MsgPaneProcess too. A
// program that is not a known agent CLI keeps its kernel name.
//
// The argv read happens only when the pgid or the kernel name changed: the
// poller calls this twice a second per pane, and a claude that runs for hours
// is the same program for all of it. Callers hold programMu.
func (p *PaneActor) programNameLocked(pgid int, comm string) string {
	if comm == "" {
		return ""
	}
	if c := p.programIdent; c.pgid == pgid && c.comm == comm {
		return c.name
	}
	name := identifyCLI(pgid, comm)
	perm := ""
	if shareAgentPrograms[name] {
		_, argv := processExecArgs(pgid)
		perm = argvPermissionMode(name, argv)
	}
	p.programIdent = programIdent{pgid: pgid, comm: comm, name: name, perm: perm}
	return name
}

// processEvent is one announcement: what happened, and to which program.
type processEvent struct{ event, program string }

// foregroundEvents turns a change of foreground program into the events a
// supervisor should see.
//
// "start" and "exit" are about the TERMINAL, not about a process tree: the pane
// handed its terminal to a program, or took it back. One program replacing
// another without returning to the shell (git opening its pager) is therefore
// an exit followed by a start — which is what someone watching the pane sees,
// and what lets a supervisor waiting on "claude exited" stop waiting.
func foregroundEvents(prev, next string) []processEvent {
	var out []processEvent
	if prev == next {
		return out
	}
	if prev != "" {
		out = append(out, processEvent{"exit", prev})
	}
	if next != "" {
		out = append(out, processEvent{"start", next})
	}
	return out
}

func (p *PaneActor) publishProcessEvent(event, program string, pgid int) {
	if p.pub == nil {
		return
	}
	// Fire-and-forget: a pane must not stall its read loop because nothing is
	// subscribed. Events are a convenience for supervisors, never the daemon's
	// own source of truth — the snapshot is.
	_ = p.pub.Send(msg.T("pane", p.id, "process"), &msg.MsgPaneProcess{
		PaneID:  p.id,
		Event:   event,
		Program: program,
		PGID:    pgid,
		At:      time.Now().UnixMilli(),
	})
}

// Program returns the pane's live foreground program name, "" at the shell
// prompt or where the platform cannot resolve it. A known agent CLI is named
// as the CLI ("claude"), not by its executable's file name ("2.1.296").
func (p *PaneActor) Program() string {
	s, _ := p.programAtomic.Load().(string)
	return s
}
