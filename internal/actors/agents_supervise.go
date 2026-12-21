// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// agents_supervise.go — SC-E3. Agents starting and supervising agents:
//
//   - lineage: an agent pane started through `rysh exec` from another pane
//     carries agent.parent = that pane. The caller id is the caller's own
//     RYSH_PANE, so it is SELF-ASSERTED (per-pane bus credentials are deferred,
//     BC-1); the tree says "as reported by the caller";
//   - limits: `agents:` max_agent_panes / max_children, checked at launch;
//   - ##agents tree: every agent pane, its parent, kind, running or not;
//   - ##agents stop-all: the ##ansa kill hard stop over EVERY agent pane
//     (agent.native or a fleet member), verified by process state, the issuing
//     pane last. `rysh stop-all --host` runs it on another machine over ssh.

// metaAgentParent is the pane that started this agent pane (self-asserted).
const metaAgentParent = "agent.parent"

// nativeAgentParent is the parent to stamp: the caller, unless it IS the pane.
func nativeAgentParent(caller, paneID string) string {
	caller = strings.TrimSpace(caller)
	if caller == "" || caller == paneID {
		return ""
	}
	return caller
}

// isAgentPane: rysh started an agent here, or the pane is a fleet member.
func isAgentPane(p ansaPane) bool {
	return strings.TrimSpace(p.meta(metaAgentNative)) != "" || p.fleetRole() != ""
}

// ansaAgentPanes selects every agent pane, nothing else. Like ansaFleetPanes it
// selects on PRESENCE: a pane with no agent stamp is never a target.
func ansaAgentPanes(panes []ansaPane) []ansaPane {
	var out []ansaPane
	for _, p := range panes {
		if isAgentPane(p) {
			out = append(out, p)
		}
	}
	return out
}

// KillAgents is the hard stop over every agent pane, the caller's pane last
// (it may be the supervisor carrying the stop), then the board's.
func (r *ansaRouter) KillAgents(caller string) ([]ansaKillOutcome, *msg.MsgAnsaRouteResult) {
	panes, err := r.tr.Panes()
	if err != nil {
		return nil, msg.AnsaRefusal(msg.AnsaErrDirectory,
			"cannot enumerate the session's panes, so no pane can be killed or ruled out: %v", err)
	}
	targets := ansaOrderFleetTargets(ansaAgentPanes(panes))
	if len(targets) == 0 {
		return nil, msg.AnsaRefusal(msg.AnsaErrUnknownTarget,
			"no agent pane in this session, so NOTHING was killed (%d panes seen)", len(panes))
	}
	ordered := make([]ansaPane, 0, len(targets))
	var self []ansaPane
	for _, p := range targets {
		if caller != "" && p.ID == caller {
			self = append(self, p)
			continue
		}
		ordered = append(ordered, p)
	}
	ordered = append(ordered, self...)
	out := make([]ansaKillOutcome, 0, len(ordered))
	for _, p := range ordered {
		o := r.killPane(p)
		// A stop stays stopped across a restart (R12), as in KillFleet.
		if !o.Native && o.Err == nil && o.Dead && strings.TrimSpace(p.meta(metaAgentNative)) != "" {
			_ = r.tr.SetMeta(p.ID, metaAgentNative, "")
		}
		out = append(out, o)
	}
	return out, nil
}

// agentLimitRefusal says why starting an agent in target (from parent) would
// break a limit, or "". A target that already is an agent pane adds none.
func agentLimitRefusal(panes []ansaPane, parent, target string, lim config.AgentLimits) string {
	open, children := 0, 0
	for _, p := range panes {
		if !isAgentPane(p) {
			continue
		}
		if p.ID == target {
			return "" // a relaunch in an existing agent pane
		}
		open++
		if parent != "" && strings.TrimSpace(p.meta(metaAgentParent)) == parent {
			children++
		}
	}
	if lim.MaxAgentPanes > 0 && open >= lim.MaxAgentPanes {
		return fmt.Sprintf("this session already has %d agent panes (agents: max_agent_panes %d)", open, lim.MaxAgentPanes)
	}
	if lim.MaxChildren > 0 && parent != "" && children >= lim.MaxChildren {
		return fmt.Sprintf("pane %s already started %d agent panes (agents: max_children %d)", parent, children, lim.MaxChildren)
	}
	return ""
}

// writeAgentTree lists every agent pane, its parent and whether a program runs.
func writeAgentTree(out *strings.Builder, panes []ansaPane, probe func(string) (string, error)) {
	agents := ansaAgentPanes(panes)
	if len(agents) == 0 {
		fmt.Fprintln(out, "no agent panes in this session")
		return
	}
	for _, p := range agents {
		kind := p.meta(metaAgentKind)
		if kind == "" {
			kind = p.meta("fleet.agent")
		}
		state := "stopped"
		if prog, err := probe(p.ID); err != nil {
			state = "unknown (not answering)"
		} else if strings.TrimSpace(prog) != "" {
			state = "running " + prog
		}
		line := fmt.Sprintf("  %s  %s  %s", p.ID, kind, state)
		if parent := strings.TrimSpace(p.meta(metaAgentParent)); parent != "" {
			line += "  parent " + parent + " (as reported by the caller)"
		}
		if role := p.fleetRole(); role != "" {
			line += "  fleet " + p.fleetName() + " [" + role + "]"
		}
		line += agentGovernanceLabel(p, kind)
		fmt.Fprintln(out, line)
	}
}

// agentGovernanceLabel says, for the kinds where it is partial, what rysh
// governs in the pane (CURSOR-GOV, KIRO-GOV): Cursor and Kiro send their model
// calls to their own services, so the proxy never meters them, and only a
// sandboxed pane's shell commands pass rysh's policy.
func agentGovernanceLabel(p ansaPane, kind string) string {
	k := nativeAgentKind(kind)
	if !simpleAgentHookGoverned(k) {
		return ""
	}
	if strings.TrimSpace(p.meta(metaAgentSandbox)) != "" {
		return "  [model calls not metered; commands checked by rysh policy]"
	}
	return "  [model calls not metered; commands not checked: start it with ##" + k + " --sandbox <profile>]"
}

// handleAgentsCommand is `##agents tree | stop-all`.
func (w *WorkspaceActor) handleAgentsCommand(out *strings.Builder, paneID string, args []string) error {
	sub := ""
	if len(args) > 0 {
		sub = strings.TrimSpace(args[0])
	}
	r := w.ansaRouterFor()
	switch sub {
	case "", "tree":
		panes, err := r.tr.Panes()
		if err != nil {
			fmt.Fprintf(out, "##agents: cannot list panes: %v\n", err)
			return err
		}
		writeAgentTree(out, panes, r.tr.Probe)
		return nil
	case "stop-all":
		outcomes, refusal := r.KillAgents(w.cliFrom)
		if refusal != nil {
			return w.ansaInterruptRefused(out, refusal)
		}
		stopped := 0
		for _, o := range outcomes {
			switch {
			case o.Err != nil:
				fmt.Fprintf(out, "  FAILED     %s: %v\n", o.PaneID, o.Err)
			case o.Dead && o.WasRunning == "":
				stopped++
				fmt.Fprintf(out, "  no-program %s\n", o.PaneID)
			case o.Dead:
				stopped++
				fmt.Fprintf(out, "  stopped    %s (was %s)\n", o.PaneID, o.WasRunning)
			default:
				fmt.Fprintf(out, "  SURVIVED   %s (was %s) — NOT verified stopped\n", o.PaneID, o.WasRunning)
			}
		}
		fmt.Fprintf(out, "%d of %d agent panes stopped and VERIFIED by process state; ##ansa resume or a session restart brings resumable ones back\n",
			stopped, len(outcomes))
		if stopped < len(outcomes) {
			return fmt.Errorf("##agents stop-all: %d of %d agent panes not verified stopped", len(outcomes)-stopped, len(outcomes))
		}
		return nil
	}
	fmt.Fprintf(out, "usage: ##agents [tree] | ##agents stop-all\n")
	return fmt.Errorf("##agents: unknown subcommand %q", sub)
}
