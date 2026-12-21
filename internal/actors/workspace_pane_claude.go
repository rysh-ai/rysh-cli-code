// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/asynkron/protoactor-go/actor"
	"github.com/google/uuid"

	"github.com/rysh-ai/rysh-cli-code/internal/agentenv"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
)

// `##pane new --claude [prompt]` — open a pane with an interactive claude in it.
//
// Three things make this worth having in rysh rather than in each supervisor
// that wants it:
//
//   - The session id is PINNED before launch and recorded in the pane's
//     metadata. claude only reports the id it chose when it exits, which is
//     exactly too late to follow a session that is still running.
//   - The prompt is handed over as argv, not typed. A prompt typed at a claude
//     that is still drawing its splash screen is silently dropped, and there is
//     no ready signal to wait for.
//   - The prompt travels through a file, because a `##` line is tokenised on
//     whitespace and re-joined with single spaces — runs of spaces collapse and
//     newlines cannot survive at all.
//
// It stays a normal interactive pane: the user can watch it, type into it, and
// take it over. Nothing here runs headless.

// claudeLaunchRetry bounds the wait for a just-created pane to exist. Pane
// creation is a message down the Workspace → Tab → Lane → PaneGroup chain, so
// the id does not exist yet when this command returns; the alias does.
const (
	claudeLaunchRetryEvery = 250 * time.Millisecond
	claudeLaunchRetries    = 40 // 10s — a cold pane group has never taken close
)

// stripClaudeFlag pulls `--claude` out of args, returning the rest and whether
// it was present. Anything left over is the prompt.
func stripClaudeFlag(args []string) (rest []string, withClaude bool) {
	for i, a := range args {
		if a == "--claude" {
			return append(append([]string{}, args[:i]...), args[i+1:]...), true
		}
	}
	return args, false
}

// handlePaneNewClaude creates the pane and schedules the launch.
func (w *WorkspaceActor) handlePaneNewClaude(ctx actor.Context, out *strings.Builder, paneID string, args []string, asJSON bool) {
	// Before a pane is opened or a prompt written: nothing changes.
	// ORG-POLICY a: the workspace policy names the agent kinds that may start.
	if why := w.managedAgentRefusal(nativeAgentClaude); why != "" {
		fmt.Fprintf(out, "\n[rysh] ##pane new --claude: %s\n  nothing was started and nothing was changed\n", why)
		w.failRysh("##pane new --claude: %s", why)
		return
	}
	if why := claudeHooksRefusal(nativeAgentClaude); why != "" {
		fmt.Fprintf(out, "\n[rysh] ##pane new --claude: %s\n  nothing was started and nothing was changed\n", why)
		w.failRysh("##pane new --claude: %s", why)
		return
	}
	opts, err := parsePaneNewClaudeArgs(args)
	if err != nil {
		fmt.Fprintf(out, "\n[rysh] ##pane new --claude: %v\n  nothing was started and nothing was changed\n", err)
		w.failRysh("##pane new --claude: %v", err)
		return
	}
	prompt := opts.Prompt
	sessionID := opts.SessionID // pinned by --session-id (BP part B)
	if sessionID == "" {
		sessionID = uuid.NewString()
	}

	promptFile := ""
	if prompt != "" {
		var err error
		promptFile, err = w.writeClaudePrompt(sessionID, prompt)
		if err != nil {
			fmt.Fprintf(out, "\n[rysh] ##pane new --claude: %v\n", err)
			w.failRysh("##pane new --claude: %v", err)
			return
		}
	}

	tab := w.resolveOriginTab(paneID)
	if tab == nil {
		fmt.Fprintf(out, "\n[rysh] no active tab\n")
		w.failRysh("no active tab")
		return
	}
	if err := w.checkLimits(1); err != nil {
		w.failRysh("%v", err)
		fmt.Fprintf(out, "\n[rysh] %v\n", err)
		return
	}

	// STACKED into the caller's group, not opened as a group of its own. Two
	// reasons, and the second is the one that bites: a claude pane belongs next
	// to whoever started it, and a pane that is the only member of its group
	// cannot currently be removed — `##pane delete` reports success and leaves
	// it on screen. A stacked pane has siblings and deletes cleanly.
	alias := w.generateUniqueAlias()
	_ = w.pub.Send(msg.T("tab", tab.id, "inbox"), &msg.MsgTabCreateStackedPane{Title: alias})
	w.resCounts.panes++
	w.restoreFocusAfterCreate(paneID)
	w.persistToKV()

	w.scheduleClaudeLaunchMsg(paneNewClaudeLaunch(alias, sessionID, promptFile, opts))

	if asJSON {
		writeJSONLine(out, NewPaneResult{Alias: alias, TabID: tab.id, SessionID: sessionID})
		return
	}

	fmt.Fprintf(out, "\n[rysh] new pane %q stacked beside the caller — starting claude\n", alias)
	fmt.Fprintf(out, "  session id : %s\n", sessionID)
	fmt.Fprintf(out, "  recorded in: ##pane meta --pane %s list\n", alias)
	if promptFile != "" {
		fmt.Fprintf(out, "  prompt     : %s\n", promptFile)
	}
}

// writeClaudePrompt stores a prompt where the pane's shell can read it back.
// Named by session id so a prompt file can always be traced to the conversation
// it started, and left in place afterwards for the same reason.
func (w *WorkspaceActor) writeClaudePrompt(sessionID, prompt string) (string, error) {
	dir := filepath.Join(w.baseDir(), ".rysh", "claude-panes")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create %s: %w", dir, err)
	}
	path := filepath.Join(dir, "prompt-"+sessionID+".txt")
	if err := os.WriteFile(path, []byte(prompt), 0o600); err != nil {
		return "", fmt.Errorf("write prompt: %w", err)
	}
	return path, nil
}

// The launch re-enters the workspace mailbox after a short delay to finish
// the job once the pane exists: a timer plus a self-addressed message, rather
// than polling here, because resolving an alias to a pane id reads workspace
// state, which belongs to the mailbox goroutine. Sending is the only thing safe
// to do from a timer.
//
// scheduleClaudeLaunchMsg is the launcher's one timer. It takes the whole
// message so a retry carries every field forward — a field added to the
// message and dropped by a hand-copied retry is the bug this shape avoids.
func (w *WorkspaceActor) scheduleClaudeLaunchMsg(m msg.MsgLaunchClaudeInPane) {
	time.AfterFunc(claudeLaunchRetryEvery, func() {
		_ = w.pub.Send(msg.T("ws", "inbox"), &m)
	})
}

// handleLaunchClaudeInPane runs on the workspace mailbox: resolve the pane,
// record what it is, and start claude in it.
func (w *WorkspaceActor) handleLaunchClaudeInPane(m *msg.MsgLaunchClaudeInPane) {
	paneID := w.resolvePaneID(m.Alias)
	if paneID == "" {
		if m.Retries > 0 {
			next := *m
			next.Retries--
			w.scheduleClaudeLaunchMsg(next)
		}
		// Out of retries: the pane never appeared, and there is nothing to
		// launch into. Silent by design — the pane's absence is already visible
		// in `##pane list`, and a workspace-level error has nowhere useful to go.
		return
	}

	// ORG-POLICY a, the choke point every rysh-made claude passes (##pane new
	// --claude, chat tasks, crew, fleet, humanoids, the board): asked here,
	// on the mailbox, before the pane is stamped or gets any input.
	if why := w.managedAgentRefusal(nativeAgentClaude); why != "" {
		w.failRysh("claude launch in pane %s: %s", paneID, why)
		meetingNotice(w.pub, paneID, "\n[rysh] claude not started: "+why+"\n")
		return
	}
	// MC-1: this launch types the plain claude line, with no sandbox, so a
	// required sandbox (sandbox.yaml or managed.agents.sandbox), or one whose
	// need cannot be read, refuses it here too.
	if why := plainClaudeSandboxRefusal(w.agentSandboxSettings()); why != "" {
		w.failRysh("claude launch in pane %s: %s", paneID, why)
		meetingNotice(w.pub, paneID, "\n[rysh] claude not started: "+why+"\n")
		return
	}
	// ONBOARD-2: mark the template pane first, so the stamp below
	// (noteAgentStarted) sends its word under every A1 rule.
	if m.Template != "" {
		if err := w.markTemplatePane(paneID, m.Template); err != nil {
			slog.Warn("onboard: template pane not marked", "err", err)
		}
	}

	// Record before launching. If claude dies on startup the pane still says
	// which session it was meant to be, which is what makes the failure
	// diagnosable instead of just empty.
	if m.Native {
		// The full design-029 stamp, which includes claude.session_id: this is
		// what lets the post-restore sweep bring the claude back.
		cwd := launchStampCwd(m.Cwd, w.paneSnapshotByID(paneID))
		w.stampNativeAgentMeta(paneID, nativeAgentClaude, cwd, m.ExtraArgs, m.SessionID, false, "")
	} else {
		_ = sendPaneMetaAsDaemon(w.pub, paneID, metaClaudeSessionID, m.SessionID) // reserved (PM-3d)
	}
	if m.PromptFile != "" {
		_ = w.pub.Send(msg.T("pane", paneID, "inbox"), &msg.MsgPaneSetMeta{
			Key: "claude.prompt_file", Value: m.PromptFile,
		})
	}
	// Name it before hiding it. A pane that is hidden and nameless cannot be
	// resolved by `##board agent visible`, which finds the board claude by
	// given-name — so the order here is what keeps it recoverable.
	if m.GivenName != "" {
		_ = w.pub.Send(msg.T("pane", paneID, "inbox"), &msg.MsgPaneSetGivenName{Name: m.GivenName})
	}
	if m.Hidden {
		if tabID := w.tabOfPane(paneID); tabID != "" {
			_ = w.pub.Send(msg.T("tab", tabID, "inbox"),
				&msg.MsgTabSetPaneHidden{PaneID: paneID, Hidden: true})
		}
	}
	_ = w.pub.Send(msg.T("pane", paneID, "inbox"), &msg.MsgPaneExecShell{
		Command: claudeLaunchLine(claudePaneLaunch{
			SessionID: m.SessionID, PromptFile: m.PromptFile, ExtraArgs: m.ExtraArgs, Resume: m.Resume, Cwd: m.Cwd,
		}),
	})
}

// plainClaudeSandboxRefusal is why a launch without a sandbox may not start, or
// "" when it may. Unknown settings refuse: unknown must not mean "no".
func plainClaudeSandboxRefusal(set sandbox.Settings, err error) string {
	if err != nil {
		return fmt.Sprintf("cannot tell whether a sandbox is required: %v", err)
	}
	if set.Required {
		return fmt.Sprintf("a sandbox is required (%s) and this launch has none; start it with ##claude --sandbox", set.RequiredReason())
	}
	return ""
}

// claudeLaunchCommand builds the shell line the pane runs. The scrub — the
// nesting markers a parent claude exports AND every credential an rc file may
// have exported into the pane shell — is agentenv's one definition, applied by
// `rysh exec-clean` (agentenv.TypedLine).
func claudeLaunchCommand(sessionID, promptFile, extraArgs string) string {
	return claudeLaunchLine(claudePaneLaunch{SessionID: sessionID, PromptFile: promptFile, ExtraArgs: extraArgs})
}

// claudeLaunchLine is claudeLaunchCommand plus `##pane new --claude`'s
// --resume (claude --resume <id>) and --cwd (the shell cds there first, so
// claude finds the session under that project).
func claudeLaunchLine(l claudePaneLaunch) string {
	sessionID, promptFile, extraArgs := l.SessionID, l.PromptFile, l.ExtraArgs
	// SP-3: the id is typed into a shell, so only a canonical uuid gets there
	// (every launch makes one with uuid.NewString; defence in depth).
	if !validAgentSessionID(sessionID) {
		return claudeRefusalLine("not starting claude: its session id is not a valid id")
	}
	if why := claudeHooksRefusal(nativeAgentClaude); why != "" {
		return claudeRefusalLine(why)
	}
	var b strings.Builder
	if l.Resume {
		b.WriteString("claude --resume ")
	} else {
		b.WriteString("claude --session-id ")
	}
	b.WriteString(sessionID)
	if extraArgs != "" {
		b.WriteString(" ")
		b.WriteString(extraArgs)
	}
	// With claude_bridge on, the lifecycle leaves claude's hooks to the bridge,
	// so a claude started without it would get no hooks at all.
	b.WriteString(claudeBridgeArgs(nativeAgentSpec{Kind: nativeAgentClaude, Args: extraArgs}))
	if promptFile != "" {
		// $(cat …) rather than the text inline: the command has already been
		// through the ## tokeniser by the time it gets here, and the file is
		// what preserved the prompt's shape across it.
		b.WriteString(` "$(cat `)
		b.WriteString(agentenv.ShellSlashes(promptFile)) // '/' on Windows too (WIN-P, posixShellPath)
		if l.PromptOnce {
			// A chat task's prompt is read once and gone (CHAT-TASK c).
			b.WriteString("; rm -f -- ")
			b.WriteString(agentenv.ShellSlashes(promptFile))
		}
		b.WriteString(`)"`)
	}
	line := agentenv.TypedLine(agentenv.Claude, b.String())
	if l.Cwd != "" {
		line = "cd " + shellQuoteAnyShell(agentenv.ShellSlashes(l.Cwd)) + " && " + line // C:/... on Windows (WIN-P)
	}
	return line
}

// paneNewClaudeLaunch is the launch `##pane new --claude` schedules. A pinned
// --session-id is the Boat agent start (BP part B, FL-1): it gets the full
// native-agent stamp, so after a sandbox stop -> resume the guest's restore
// sweep resumes it on its current session (FL1-3). A plain launch stays the
// human's to bring back.
func paneNewClaudeLaunch(alias, sessionID, promptFile string, opts paneNewClaudeOptions) msg.MsgLaunchClaudeInPane {
	return msg.MsgLaunchClaudeInPane{
		Alias: alias, SessionID: sessionID, PromptFile: promptFile, Retries: claudeLaunchRetries,
		Resume: opts.Resume, Cwd: opts.Cwd, Native: opts.SessionID != "",
	}
}

// launchStampCwd is the directory a native launch stamps as agent.cwd: --cwd
// when given (the shell only cds there in the typed line, so the pane's own
// directory is still the old one), else the pane's directory.
func launchStampCwd(cwd string, snap *domain.PaneSnapshot) string {
	if cwd != "" {
		return cwd
	}
	d, _ := nativeAgentCwd(snap)
	return d
}
