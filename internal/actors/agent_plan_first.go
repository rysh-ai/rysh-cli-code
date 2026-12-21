// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/hooks"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// agent_plan_first.go — E7-CORE plan-first (out/e7-core-plan-first-design.md,
// security-lead ledger 491). A pane with plan-first on may read and plan, but
// its agent cannot write a file, run a command or call an MCP tool until the
// plan is approved from outside the pane. The gate is a fixed property of the
// agent process, built into its launch line here; every line that starts or
// resumes the pane's agent asks planFirstLine, and a launch that cannot carry
// the gate starts nothing:
//
//	claude   --permission-mode plan + an INLINE --settings whose PreToolUse line
//	         is `rysh hook emit --plan-first || exit 2` (hooks/bridge.go)
//	codex    -s read-only -a never: codex's own sandbox, no escalation asks
//	cursor   refused: no hook or sandbox flag rysh can hold it with
//	opencode refused, likewise
//
// The user's own flags win everywhere else (agent_mode.go); here a flag that
// would undo the gate is refused instead, naming it.

const (
	metaAgentPlanFirst    = "agent.plan_first"
	metaAgentPlanApproved = "agent.plan.approved"
)

// planFirstGate reports whether a pane's gate is on.
func planFirstGate(meta func(string) string) bool {
	return strings.TrimSpace(meta(metaAgentPlanFirst)) == "1" && strings.TrimSpace(meta(metaAgentPlanApproved)) == ""
}

var claudePlanFirstInline atomic.Value // string

// setClaudePlanFirstSettings sets the inline --settings JSON of a gated claude
// ("" = none could be built: gated claude panes are then refused).
func setClaudePlanFirstSettings(s string) { claudePlanFirstInline.Store(s) }

func claudePlanFirstSettings() string {
	s, _ := claudePlanFirstInline.Load().(string)
	return s
}

// buildClaudePlanFirstSettings renders the inline JSON: rysh by its resolved
// absolute path (ledger 491 PL-1), compact so the typed line stays one line.
func buildClaudePlanFirstSettings(ryshDir, session string) (string, error) {
	dir, err := filepath.Abs(ryshDir)
	if err != nil {
		return "", err
	}
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return "", err
	}
	b, err := hooks.ClaudeSettingsFor(self, dir, session, true)
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	if err := json.Compact(&out, b); err != nil {
		return "", err
	}
	return out.String(), nil
}

// managedClaudeSettingsPaths are claude's managed settings files, the one
// layer above --settings (code.claude.com/docs/en/settings). A test seam.
var managedClaudeSettingsPaths = []string{
	"/Library/Application Support/ClaudeCode/managed-settings.json",
	"/etc/claude-code/managed-settings.json",
}

// managedSettingsDropHooks is why a managed settings file could switch the
// gate's hook off, or "" when none can. It fails closed: a file that exists
// but cannot be read or parsed counts as dropping them.
func managedSettingsDropHooks() string {
	for _, p := range managedClaudeSettingsPaths {
		b, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Sprintf("claude's managed settings %s cannot be read", p)
		}
		var m map[string]json.RawMessage
		if json.Unmarshal(b, &m) != nil {
			return fmt.Sprintf("claude's managed settings %s do not parse", p)
		}
		for _, k := range []string{"disableAllHooks", "allowManagedHooksOnly"} {
			if v, ok := m[k]; ok && strings.TrimSpace(string(v)) != "false" {
				return fmt.Sprintf("claude's managed settings %s set %s", p, k)
			}
		}
		if _, ok := m["strictPluginOnlyCustomization"]; ok {
			return fmt.Sprintf("claude's managed settings %s set strictPluginOnlyCustomization", p)
		}
	}
	return ""
}

// planFirstUndoFlags are the user flags that would undo the gate.
var planFirstUndoFlags = map[string][]string{
	nativeAgentClaude: {
		"--dangerously-skip-permissions", "--allow-dangerously-skip-permissions", "--permission-mode",
		"--settings", "--bare", "--setting-sources",
	},
	nativeAgentCodex: {
		"-s", "--sandbox", "-a", "--ask-for-approval", "--dangerously-bypass-approvals-and-sandbox", "--yolo",
		"--approve-for-me", "--not-so-yolo", "--full-auto",
	},
}

// codexPlanFirstConfigKeys are config keys a `-c` could undo the sandbox with.
var codexPlanFirstConfigKeys = []string{"sandbox_mode", "approval_policy", "sandbox_workspace_write", "sandbox_permissions"}

// planFirstLine returns args with the gate's flags put first, or why the gated
// agent must not start. sandbox is the pane's rysh sandbox profile.
func planFirstLine(kind, args, sandbox string) (string, string) {
	kind = nativeAgentKind(kind)
	if kind != nativeAgentClaude && kind != nativeAgentCodex {
		return "", fmt.Sprintf("plan-first: %s has no hook or sandbox flag rysh can enforce plan-first with — not started", kind)
	}
	if strings.TrimSpace(sandbox) != "" {
		return "", fmt.Sprintf("plan-first: a %s pane under a sandbox profile cannot carry the gate — not started", kind)
	}
	for _, f := range strings.Fields(args) {
		name := f
		if i := strings.IndexByte(f, '='); i > 0 {
			name = f[:i]
		}
		for _, undo := range planFirstUndoFlags[kind] {
			if name == undo {
				return "", fmt.Sprintf("plan-first: %s would undo the gate until the plan is approved — %s not started", undo, kind)
			}
		}
	}
	if kind == nativeAgentCodex {
		for _, k := range codexPlanFirstConfigKeys {
			if strings.Contains(args, k) {
				return "", fmt.Sprintf("plan-first: -c %s would undo the gate until the plan is approved — codex not started", k)
			}
		}
		return strings.TrimSpace("-s read-only -a never " + args), ""
	}
	if claudePlanFirstSettings() == "" {
		return "", "plan-first: the gate's settings could not be built — claude not started"
	}
	if why := managedSettingsDropHooks(); why != "" {
		return "", "plan-first: " + why + ", which can switch the gate off — claude not started"
	}
	return strings.TrimSpace("--permission-mode plan " + args), ""
}

// planFirstBridgeArgs is the inline --settings of a gated claude.
func planFirstBridgeArgs() string {
	return " --settings " + shellQuoteAnyShell(claudePlanFirstSettings())
}

// ---------------------------------------------------------------------------
// ##pane plan-first on|off [<pane id>] · ##pane plan approve <pane id>
// ---------------------------------------------------------------------------

// planFirstClaudeSessionExists is claudeSessionExists (a test seam).
var planFirstClaudeSessionExists = claudeSessionExists

const planFirstUsage = "usage: ##pane plan-first on|off [<pane id>]   ·   ##pane plan approve <pane id>"

// handlePanePlanFirst runs the plan-first commands for the calling pane.
func (w *WorkspaceActor) handlePanePlanFirst(out *strings.Builder, callerPane string, args []string) {
	setMeta := func(pane, key, value string) error { return sendPaneMetaAsDaemon(w.pub, pane, key, value) }
	now := func() string { return time.Now().UTC().Format(time.RFC3339) }
	if err := planFirstCommandVia(out, w.ansaRouterFor(), setMeta, now, callerPane, args); err != nil {
		w.failRysh("%v", err)
	}
}

// planFirstCommandVia switches or lifts a pane's gate. Lifting it (off,
// approve) is refused from the gated pane itself; the origin pane is
// self-asserted (review.go), so that is defence in depth: the boundary is that
// a gated agent has no tool that reaches the command bus. A running agent
// changes state only by a restart from its own conversation, so no live
// process ever changes its mind; with no recorded session id nothing is
// restarted (no --last guess) and the output says the running agent keeps its
// old state.
func planFirstCommandVia(out *strings.Builder, r *ansaRouter, setMeta func(pane, key, value string) error, now func() string, caller string, args []string) error {
	fail := func(format string, a ...any) error {
		s := fmt.Sprintf(format, a...)
		fmt.Fprintf(out, "##pane %s\n", s)
		return errors.New(s)
	}
	var target string
	var on, approve bool
	switch {
	case len(args) >= 2 && len(args) <= 3 && args[0] == "plan-first" && (args[1] == "on" || args[1] == "off"):
		on, target = args[1] == "on", caller
		if len(args) == 3 {
			target = args[2]
		}
	case len(args) == 3 && args[0] == "plan" && args[1] == "approve":
		approve, target = true, args[2]
	default:
		return fail("%s", planFirstUsage)
	}
	if target = strings.TrimSpace(target); target == "" {
		return fail("plan-first: no pane (%s)", planFirstUsage)
	}
	if !on && target == strings.TrimSpace(caller) {
		return fail("plan-first: the gate of pane %s cannot be lifted from that pane itself — approve it from another pane", target)
	}
	panes, err := r.tr.Panes()
	if err != nil {
		return fail("plan-first: cannot list panes: %v — nothing changed", err)
	}
	var p *ansaPane
	for i := range panes {
		if panes[i].ID == target {
			p = &panes[i]
		}
	}
	if p == nil {
		return fail("plan-first: no pane %s — nothing changed", target)
	}
	if !on && strings.TrimSpace(p.meta(reviewMetaPR)) != "" {
		// Design 139: a pull request reviewer reads a stranger's code; its
		// gate is never lifted, from any pane.
		return fail("plan-first: pane %s reviews a pull request: its gate is never lifted — nothing changed", target)
	}
	kind := strings.TrimSpace(p.meta(metaAgentKind))
	if kind == "" {
		kind = strings.TrimSpace(p.meta("fleet.agent"))
	}
	if kind == "" {
		return fail("plan-first: pane %s runs no agent rysh started (##claude, ##codex) — nothing changed", target)
	}
	if why := reviewPRPaneRefusal(*p, nativeAgentSessionID(kind, p.ID, p.meta), r.reviewState); why != "" {
		// Design 139 N-5: a reviewer's gate is set by ##review pr only, and
		// a plan-first restart would bring it back without its read root.
		return fail("plan-first: %s — nothing changed", why)
	}
	// ORG-POLICY a: the restart below is a start.
	if why := r.refuseAgent(nativeAgentKind(kind)); why != "" {
		return fail("plan-first: %s — nothing changed", why)
	}
	if approve && !planFirstGate(p.meta) {
		return fail("plan-first: pane %s is not waiting for a plan approval — nothing changed", target)
	}

	var writes [][2]string
	switch {
	case on:
		writes = [][2]string{{metaAgentPlanFirst, "1"}, {metaAgentPlanApproved, ""}}
	case approve:
		writes = [][2]string{{metaAgentPlanApproved, now()}}
	default:
		writes = [][2]string{{metaAgentPlanFirst, ""}, {metaAgentPlanApproved, ""}}
	}
	// The restart line is built from the new state, on a copy, before anything
	// is written: a line that cannot be built changes nothing.
	next := *p
	next.Meta = make(map[string]string, len(p.Meta)+2)
	for k, v := range p.Meta {
		next.Meta[k] = v
	}
	for _, kv := range writes {
		next.Meta[kv[0]] = kv[1]
	}
	if on {
		if _, why := planFirstLine(kind, ansaPaneAgentArgs(next), next.meta(metaAgentSandbox)); why != "" {
			return fail("%s — nothing changed", why)
		}
	}
	sid := nativeAgentSessionID(kind, next.ID, next.meta)
	prog, perr := r.tr.Probe(next.ID)
	// "unverified:claude" is a running claude rysh has not verified (P4 found
	// it on a real pane). Anything rysh cannot place is not "nothing running".
	running := perr == nil && strings.TrimPrefix(prog, unverifiedPrefix) == nativeAgentKind(kind)
	unknown := perr != nil || (prog != "" && !running)
	line := ""
	if running && sid != "" {
		if nativeAgentKind(kind) == nativeAgentClaude && !planFirstClaudeSessionExists(sid) {
			// No transcript yet (a claude that never had a prompt): `--resume`
			// would find nothing and exit. Re-pin the same id, as the restore
			// sweep does (nativeResumePlanWith), with the pane's new state.
			// MC-1c: the line has no sandbox, so a sandboxed pane, or a
			// required sandbox, refuses it as ansaResumeLine does.
			if sb := strings.TrimSpace(next.meta(metaAgentSandbox)); sb != "" {
				return fail("plan-first: pane %s runs under sandbox profile %q and this restart would start it without one — nothing changed", target, sb)
			}
			if r.agentSandbox != nil {
				if why := plainClaudeSandboxRefusal(r.agentSandbox()); why != "" {
					return fail("plan-first: pane %s: %s — nothing changed", target, why)
				}
			}
			line = nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentClaude, SessionID: sid, Args: ansaPaneAgentArgs(next),
				Cwd: ansaPaneCwd(next), Mode: agentModeFromMeta(next.meta)})
		} else if line, err = r.resumeLine(next, kind, sid); err != nil {
			return fail("plan-first: pane %s cannot be restarted: %v — nothing changed", target, err)
		}
	}
	for _, kv := range writes {
		if err := setMeta(target, kv[0], kv[1]); err != nil {
			return fail("plan-first: could not record %s on pane %s: %v — nothing was restarted", kv[0], target, err)
		}
	}
	state := "gated: it can read and plan, nothing else, until ##pane plan approve " + target
	switch {
	case approve:
		state = "approved: ungated"
	case !on:
		state = "ungated (plan-first off)"
	}
	slog.Info("plan-first", "pane", target, "state", state, "by", caller)
	switch {
	case unknown:
		what := fmt.Sprintf("%q", prog)
		if perr != nil {
			what = "a program rysh could not read (" + perr.Error() + ")"
		}
		fmt.Fprintf(out, "[rysh] pane %s is now %s at its next start — NOT restarted: it runs %s, not a %s rysh can restart; whatever runs there now is NOT gated (or NOT ungated) until you restart its agent\n",
			target, state, what, kind)
	case !running:
		fmt.Fprintf(out, "[rysh] pane %s is now %s; no %s is running in it, so its next start applies it\n", target, state, kind)
	case sid == "":
		fmt.Fprintf(out, "[rysh] pane %s is now %s at its next start — not restarted: no recorded %s session id (rysh does not guess one); the running %s keeps its old state until you restart it\n",
			target, state, kind, kind)
	default:
		o := r.killPane(next)
		if o.Err != nil || !o.Dead {
			fmt.Fprintf(out, "[rysh] pane %s is now %s at its next start — the running %s was NOT verified stopped and keeps its old state until it restarts\n", target, state, kind)
			return nil
		}
		if err := r.tr.Deliver(next.ID, msg.AnsaModeShell, line, ""); err != nil {
			fmt.Fprintf(out, "[rysh] pane %s is now %s — %s stopped but not resumed: %v (run ##%s --resume in it)\n", target, state, kind, err, kind)
			return nil
		}
		fmt.Fprintf(out, "[rysh] pane %s is now %s — %s restarted from its own conversation (session %s)\n", target, state, kind, sid)
	}
	return nil
}
