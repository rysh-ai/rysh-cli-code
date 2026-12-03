// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"regexp"
	"strings"
)

// agent_mode.go — SC-E7. Per-pane session controls for the agent CLIs: plan,
// effort, model and fast, stored on the pane (agent.mode.plan, agent.effort,
// agent.model, agent.mode.fast) and applied to every launch AND resume through ONE table of
// each CLI's documented flags. A switch a CLI does not document is refused,
// naming the CLI, never guessed:
//
//	          plan                      effort                               model
//	claude    --permission-mode plan    --effort low|medium|high|xhigh|max   --model
//	codex     —                         -c model_reasoning_effort=low|medium|high   -m
//	cursor    --mode=plan               —                                    --model
//	opencode  —                         —                                    —
//
// Fast (E7-CORE): claude's is the fastMode settings key
// (code.claude.com/docs/en/settings-reference), so it goes into the one inline
// --settings claude takes, merged with the hooks bridge (claudeBridgeArgs);
// codex's is -c service_tier=fast -c features.fast_mode=true
// (developers.openai.com/codex/speed). cursor and opencode document none, so
// `##pane mode fast on` is refused for them. The user's own flags in
// `##<agent> <args>` always win over the pane's mode.

const (
	metaAgentModePlan = "agent.mode.plan"
	metaAgentEffort   = "agent.effort"
	metaAgentModel    = "agent.model"
	metaAgentModeFast = "agent.mode.fast"
)

// agentMode is a pane's session controls.
type agentMode struct {
	Plan   bool
	Effort string
	Model  string
	Fast   bool
	// PlanFirst: the pane's plan-first gate is on (agent_plan_first.go).
	PlanFirst bool
}

func (m agentMode) empty() bool { return !m.Plan && m.Effort == "" && m.Model == "" && !m.Fast }

var agentModelRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,99}$`)

var agentEfforts = map[string][]string{
	nativeAgentClaude: {"low", "medium", "high", "xhigh", "max"},
	nativeAgentCodex:  {"low", "medium", "high"},
	// kiro.dev/docs/reference/cli-commands: --effort <low|medium|high|xhigh|max>.
	nativeAgentKiro: {"low", "medium", "high", "xhigh", "max"},
	// T3-1b (c). pi-mono docs/cli.md: --thinking off..max.
	nativeAgentPi: {"off", "minimal", "low", "medium", "high", "xhigh", "max"},
	// dev.meta.ai/docs/muse-code/configuration: --reasoning-effort; Meta's
	// provider rejects "none", so it is left out. fx documents --effort but
	// not its levels, so fx takes none here.
	nativeAgentMuse: {"minimal", "low", "medium", "high", "xhigh", "max", "ultra"},
}

// agentEffortFlag is the effort flag where it is not --effort.
var agentEffortFlag = map[string]string{
	nativeAgentPi:   "--thinking",
	nativeAgentMuse: "--reasoning-effort",
}

// agentModeFlags is the CLI flags for m on kind, or why kind cannot take it.
func agentModeFlags(kind string, m agentMode) ([]string, error) {
	kind = nativeAgentKind(kind)
	var out []string
	if m.Plan {
		switch kind {
		case nativeAgentClaude:
			out = append(out, "--permission-mode", "plan")
		case nativeAgentCursor:
			out = append(out, "--mode=plan")
		default:
			return nil, fmt.Errorf("%s has no documented plan mode flag", kind)
		}
	}
	if m.Effort != "" {
		allowed, ok := agentEfforts[kind]
		if !ok {
			return nil, fmt.Errorf("%s has no documented reasoning-effort flag (choose a model instead)", kind)
		}
		valid := false
		for _, e := range allowed {
			valid = valid || e == m.Effort
		}
		if !valid {
			return nil, fmt.Errorf("%s takes effort %s, not %q", kind, strings.Join(allowed, "|"), m.Effort)
		}
		if kind == nativeAgentCodex {
			out = append(out, "-c", "model_reasoning_effort="+m.Effort)
		} else if f := agentEffortFlag[kind]; f != "" {
			out = append(out, f, m.Effort)
		} else {
			out = append(out, "--effort", m.Effort)
		}
	}
	if m.Model != "" {
		if !agentModelRE.MatchString(m.Model) {
			return nil, fmt.Errorf("%s: %q is not a model name", kind, m.Model)
		}
		switch kind {
		case nativeAgentClaude, nativeAgentCursor, nativeAgentKiro, nativeAgentAntigravity,
			nativeAgentPi, nativeAgentMuse, nativeAgentFx:
			// --model: kiro.dev/docs/reference/cli-commands,
			// antigravity.google/docs/cli/reference, pi-mono docs/cli.md,
			// dev.meta.ai/docs/muse-code/configuration, fx.sh/docs/using-fx/cli.
			out = append(out, "--model", m.Model)
		case nativeAgentCodex:
			out = append(out, "-m", m.Model)
		default:
			return nil, fmt.Errorf("%s has no documented model flag (set the model in its own config)", kind)
		}
	}
	if m.Fast {
		switch kind {
		case nativeAgentClaude:
			// a settings key, not a flag: claudeBridgeArgs puts it in --settings
		case nativeAgentCodex:
			out = append(out, "-c", "service_tier=fast", "-c", "features.fast_mode=true")
		default:
			return nil, fmt.Errorf("%s has no documented fast-mode switch", kind)
		}
	}
	return out, nil
}

// agentModeFromMeta reads a pane's stored mode.
func agentModeFromMeta(meta func(string) string) agentMode {
	return agentMode{
		Plan:   strings.TrimSpace(meta(metaAgentModePlan)) == "1",
		Effort: strings.TrimSpace(meta(metaAgentEffort)),
		Model:  strings.TrimSpace(meta(metaAgentModel)),
		Fast:   strings.TrimSpace(meta(metaAgentModeFast)) == "1",

		PlanFirst: planFirstGate(meta),
	}
}

// modeFlagNames are the user flags that override each mode flag.
var modeFlagNames = map[string][]string{
	"--permission-mode": {"--permission-mode"},
	"--effort":          {"--effort"},
	"--model":           {"--model", "-m"},
	"-m":                {"--model", "-m"},
	"--mode=plan":       {"--mode", "--plan"},
}

// mergeModeArgs puts the pane's mode flags before the user's args, dropping any
// the user already set themselves.
func mergeModeArgs(modeFlags []string, userArgs string) string {
	user := strings.Fields(userArgs)
	has := func(names ...string) bool {
		for _, u := range user {
			name := u
			if i := strings.IndexByte(u, '='); i > 0 {
				name = u[:i]
			}
			for _, n := range names {
				if name == n {
					return true
				}
			}
		}
		return false
	}
	// A codex -c key the user sets themselves wins over the pane's.
	userSetsCodexKey := func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return strings.Contains(userArgs, k+"=")
	}
	var out []string
	for i := 0; i < len(modeFlags); i++ {
		f := modeFlags[i]
		group := []string{f}
		if f != "--mode=plan" && i+1 < len(modeFlags) {
			group = append(group, modeFlags[i+1])
			i++
		}
		switch {
		case f == "-c":
			if userSetsCodexKey(group[len(group)-1]) {
				continue
			}
		case has(modeFlagNames[f]...):
			continue
		}
		out = append(out, group...)
	}
	return strings.TrimSpace(strings.Join(append(out, user...), " "))
}

// withMode returns args with the pane's mode merged in (an invalid stored mode
// is ignored: it was validated when it was set).
func withMode(kind string, m agentMode, args string) string {
	if m.empty() {
		return args
	}
	flags, err := agentModeFlags(kind, m)
	if err != nil || len(flags) == 0 {
		return args
	}
	return mergeModeArgs(flags, args)
}

// handlePaneMode is `##pane mode [plan on|off] [effort <level>|off] [model <m>|off] [fast on|off]`.
func (w *WorkspaceActor) handlePaneMode(out *strings.Builder, paneID string, args []string) {
	snap := w.paneSnapshotByID(paneID)
	meta := func(k string) string {
		if snap == nil || snap.Meta == nil {
			return ""
		}
		return snap.Meta[k]
	}
	kind := strings.TrimSpace(meta(metaAgentKind))
	if kind == "" {
		fmt.Fprintf(out, "##pane mode: this pane runs no agent rysh started (##claude, ##codex, ##cursor, ##opencode, ##grok, ##kiro, ##antigravity, ##acp, ##pi, ##muse, ##fx)\n")
		w.failRysh("##pane mode: not an agent pane")
		return
	}
	m := agentModeFromMeta(meta)
	if len(args) == 0 {
		fmt.Fprintf(out, "%s pane: plan %v, effort %q, model %q, fast %v (applies at the next start or resume)\n", kind, m.Plan, m.Effort, m.Model, m.Fast)
		return
	}
	for i := 0; i < len(args); i += 2 {
		if i+1 >= len(args) {
			fmt.Fprintf(out, "usage: ##pane mode [plan on|off] [effort <level>|off] [model <name>|off] [fast on|off]\n")
			w.failRysh("##pane mode: missing value for %q", args[i])
			return
		}
		key, val := args[i], strings.TrimSpace(args[i+1])
		switch key {
		case "plan":
			m.Plan = val == "on"
		case "effort":
			m.Effort = map[bool]string{true: "", false: val}[val == "off"]
		case "model":
			m.Model = map[bool]string{true: "", false: val}[val == "off"]
		case "fast":
			m.Fast = val == "on"
		default:
			fmt.Fprintf(out, "usage: ##pane mode [plan on|off] [effort <level>|off] [model <name>|off] [fast on|off]\n")
			w.failRysh("##pane mode: unknown switch %q", key)
			return
		}
	}
	if _, err := agentModeFlags(kind, m); err != nil {
		fmt.Fprintf(out, "##pane mode: %v — nothing changed\n", err)
		w.failRysh("##pane mode: %v", err)
		return
	}
	on := func(b bool) string { return map[bool]string{true: "1"}[b] }
	for _, kv := range [][2]string{{metaAgentModePlan, on(m.Plan)}, {metaAgentEffort, m.Effort}, {metaAgentModel, m.Model}, {metaAgentModeFast, on(m.Fast)}} {
		_ = sendPaneMetaAsDaemon(w.pub, paneID, kv[0], kv[1])
	}
	fmt.Fprintf(out, "%s pane mode set: plan %v, effort %q, model %q, fast %v — applies at the next start or resume (your own ##%s flags still win)\n",
		kind, m.Plan, m.Effort, m.Model, m.Fast, kind)
}
