// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	sharedagentic "github.com/rysh-ai/rysh-cli-shared/agentic"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
)

// loadPolicy loads the project policy and merges the org policy over it
// (design 013 §1, strictest-wins). The single load path for session start and
// ##policy reload, so neither can skip the org file. LoadOrg fails closed on a
// configured-but-missing org file; Merge fails closed on either side's error.
func (w *WorkspaceActor) loadPolicy() *policy.Policy {
	project := policy.Load(w.cfg.RyshDir)
	if w.workspaceUntrustedNow() {
		// WT-3: a policy.yaml the user has not trusted may restrict, never
		// loosen — its auto_approve and bash.allow are dropped, so only the
		// org/user policy can auto-approve.
		project.AutoApprove, project.BashAllow = nil, nil
	}
	return policy.Merge(policy.LoadOrg(w.orgPolicyFile()), project)
}

// centralPolicyFile is where a policy document pulled from rysh-server is
// cached (design 023 §4.7). It is a normal org-policy FILE on purpose: LoadOrg +
// Merge (strictest-wins, lower-ceiling-wins) already exist and are tested, so
// central distribution only changes where the org file comes from — never what
// it means, and never how it merges.
const centralPolicyFile = "org-policy-central.yaml"

// mergeRules is the merge: section of the policy as it is on disk now, for
// the review door's merge gate (SC-C2), which runs off the actor goroutine:
// it reads only the config and centralPolicySeen, never actor state. The
// same org-file choice as orgPolicyFile.
func mergeRulesFor(ryshDir, orgFile string, central *atomic.Pointer[string]) func() policy.MergeRules {
	return func() policy.MergeRules {
		org := strings.TrimSpace(orgFile)
		if org == "" {
			if p := central.Load(); p != nil {
				if _, err := os.Stat(*p); err == nil {
					org = *p
				}
			}
		}
		return policy.Merge(policy.LoadOrg(org), policy.Load(ryshDir)).MergeRules()
	}
}

// orgPolicyFile resolves which org policy the merge reads.
//
// An explicitly configured `policy.org_file` always wins: it is a deliberate
// operator choice on this machine, and silently replacing it with a document
// from the network would be the wrong kind of surprise. The central document is
// used when no local org file is configured.
func (w *WorkspaceActor) orgPolicyFile() string {
	if p := strings.TrimSpace(w.cfg.Policy.OrgFile); p != "" {
		return p
	}
	if w.centralPolicyPath == "" {
		return ""
	}
	if _, err := os.Stat(w.centralPolicyPath); err != nil {
		return ""
	}
	return w.centralPolicyPath
}

// applyCentralPolicy caches a pulled document and re-applies policy.
//
// It runs in the workspace mailbox (the ledger client hands it over rather than
// touching actor state from its own goroutine), so the reload here is the same
// one `##policy reload` performs — fail-closed on an unparseable document
// included. A malformed CENTRAL policy must not be softer than a malformed
// local one (023 §4.3).
func (w *WorkspaceActor) applyCentralPolicy(body []byte) {
	if len(body) == 0 || w.cfg.RyshDir == "" {
		return
	}
	if p := strings.TrimSpace(w.cfg.Policy.OrgFile); p != "" {
		slog.Info("policy: a central document was pulled but policy.org_file is "+
			"configured locally, so the local file still governs", "org_file", p)
		return
	}
	path := filepath.Join(w.cfg.RyshDir, centralPolicyFile)
	if err := os.MkdirAll(w.cfg.RyshDir, 0o700); err != nil {
		slog.Warn("policy: cannot create the rysh dir for the central document", "err", err)
		return
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		slog.Warn("policy: cannot cache the central document", "path", path, "err", err)
		return
	}
	w.centralPolicyPath = path
	w.centralPolicySeen.Store(&path)
	w.policy = w.loadPolicy()
	w.syncPolicyGate()
	if w.policy.Err != nil {
		// Fail-closed, and say so where a user will see it: a central policy
		// that does not parse is a policy failure, not an absence of policy.
		slog.Error("policy: the central document did not parse — policy is failing closed",
			"err", w.policy.Err)
		// Every pane hears it: a policy failure is a session-wide condition,
		// and the user is not necessarily looking at the pane that noticed.
		for _, id := range w.collectAllPaneIDs() {
			_ = w.pub.SendPaneRyshOutput(id,
				"[policy] the central policy from rysh-server did not parse — "+
					"failing closed: "+w.policy.Err.Error()+"\n")
		}
		return
	}
	slog.Info("policy: applied the central document from rysh-server", "path", path)
}

// handlePolicyCommand implements ##policy (design 013):
//
//	##policy          show the loaded policy (rules, budgets, proxy-required,
//	                  org policy provenance when one is active)
//	##policy reload   re-read .rysh/policy.yaml + the org policy file and
//	                  re-apply (fail-closed)
func (w *WorkspaceActor) handlePolicyCommand(out *strings.Builder, paneID string, args []string) {
	sub := ""
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
	}
	switch sub {
	case "reload":
		w.policy = w.loadPolicy()
		w.syncPolicyGate()
		if w.policy.Err != nil {
			fmt.Fprintf(out, "%s", w.policy.Summary())
			return
		}
		w.applyPolicy(out)
		fmt.Fprintf(out, "%s", w.policy.Summary())
		w.renderRequiredSecretStatus(out)
	case "", "show", "status":
		if w.policy == nil {
			w.policy = policy.Empty()
		}
		fmt.Fprintf(out, "%s", w.policy.Summary())
		w.renderManaged(out)
		w.renderRequiredSecretStatus(out)
	default:
		fmt.Fprintf(out, "usage: ##policy [show] | ##policy reload\n")
		w.failRyshUsage("unknown ##policy subcommand: %q", sub)
	}
}

// policyGateBlocked is the shared fail-closed check for every actor that
// dispatches agentic work but cannot see WorkspaceActor state.
//
// It returns true when the caller must refuse. `where` names the dispatch site
// in the log so a refusal is traceable; `notifyPaneID` may be empty for
// headless dispatch (agents, autonomous loops) where there is no pane to write
// to — the refusal is still logged at error level.
func policyGateBlocked(pub *msg.NATSPublisher, notifyPaneID, where string) bool {
	reason, blocked := policy.Blocked()
	if !blocked {
		return false
	}
	slog.Error("policy: governed execution refused (fail-closed)",
		"where", where, "reason", reason)
	if pub != nil && notifyPaneID != "" {
		_ = pub.SendPaneRyshOutput(notifyPaneID, policy.BlockedMessage(reason))
	}
	return true
}

// syncPolicyGate publishes the loaded policy's posture to the process-global
// fail-closed gate, so dispatch sites that cannot see WorkspaceActor state
// (PaneActor, AgentRegistryActor, HumanoidActor — including the network-facing
// remote-exec and inbound-channel paths) refuse governed execution too.
//
// Called on initial load and on every ##policy reload.
func (w *WorkspaceActor) syncPolicyGate() {
	// Memory rules first: they fail closed on their own (MemoryRules) and must
	// follow every load, including the early returns below.
	w.syncMemoryPolicy()
	// SC-E8: the org policy's managed: section (model, pane env, privacy).
	w.syncManagedPolicy()
	// Design 119 S1: the remote: section's approval rule and max_scope.
	w.syncWebRemoteRules()
	w.reportPolicyApplied() // SC-E8 item 4: the version (or failed) the next pull reports
	if w.policy != nil && w.policy.Err != nil {
		path := w.policy.Path
		if path == "" {
			path = ".rysh/policy.yaml"
		}
		slog.Error("policy: failed to load — governed execution blocked (fail-closed)",
			"err", w.policy.Err, "path", path)
		// "load", not "parse": a configured-but-missing org file (tamper
		// signal) blocks through the same path as a parse failure.
		policy.SetBlocked(fmt.Sprintf("%s failed to load: %v", path, w.policy.Err))
		// Unknown fs rules refuse every checked access (design 068); agents
		// are blocked anyway, this also covers file browse.
		failed := policy.FailClosedFS(fmt.Sprintf("%s failed to load", path))
		policy.SetActiveFS(failed)
		w.publishSandboxRules(failed)
		// A broken policy applies no rules; the fail-closed gate above refuses
		// execution anyway, so clear any previously-installed approval policy.
		sharedagentic.SetApprovalPolicy(nil)
		return
	}
	w.publishFSRules()
	// Required-secret presence (design 013 snat.required): fail-closed if any
	// required secret is not registered for redaction, so agents don't run while
	// a credential the operator flagged could leak in the clear. This clears
	// automatically once the secret is registered — afterSecretMutation re-runs
	// this on every ##secret change.
	if missing := w.missingRequiredSecrets(); len(missing) > 0 {
		slog.Error("policy: required secrets not registered — governed execution blocked (fail-closed)",
			"missing", missing)
		policy.SetBlocked("required secret(s) not registered for redaction: " +
			strings.Join(missing, ", ") + " — add with `##secret new <NAME> <VALUE>` (clears automatically)")
		sharedagentic.SetApprovalPolicy(nil)
		return
	}
	policy.ClearBlocked()
	w.installApprovalPolicy()
}

// renderRequiredSecretStatus appends the snat.required presence status to
// ##policy output, so the operator sees which required secrets are still
// missing (and thus blocking) versus registered.
func (w *WorkspaceActor) renderRequiredSecretStatus(out *strings.Builder) {
	if w.policy == nil || len(w.policy.SNATRequired) == 0 {
		return
	}
	if missing := w.missingRequiredSecrets(); len(missing) > 0 {
		fmt.Fprintf(out, "  snat required: BLOCKED — missing %v (add with `##secret new <NAME> <VALUE>`)\n", missing)
		w.failRysh("snat required: BLOCKED — missing %v (add with `##secret new <NAME> <VALUE>`)", missing)
	} else {
		fmt.Fprintf(out, "  snat required: all registered ✓\n")
	}
}

// afterSecretMutation re-syncs after a ##secret change: it refreshes the
// SecretNAT known tier and re-evaluates the fail-closed gate, so registering a
// snat.required secret clears its block (and removing one re-imposes it) without
// a ##policy reload.
func (w *WorkspaceActor) afterSecretMutation() {
	w.pushKnownSecrets()
	w.syncPolicyGate()
}

// installApprovalPolicy publishes the loaded policy's bash-allow/deny and
// approval auto-approve/always-gate rules to the process-global approval hook
// (design 013), so the orchestrator's per-tool-call approval decision consumes
// them. Mirrors syncPolicyGate's cross-boundary approach: the orchestrator runs
// in rysh-shared and cannot import this package, so the matching runs here and
// the verdict is injected. Called on initial load and every ##policy reload.
func (w *WorkspaceActor) installApprovalPolicy() {
	f := w.approvalPolicyFunc()
	setInstalledApprovalPolicy(f)
	if f == nil {
		sharedagentic.SetApprovalPolicy(nil)
		return
	}
	sharedagentic.SetApprovalPolicy(f)
}

// installedApproval keeps the approval decision the workspace last installed,
// so paths outside the orchestrator (a listener's shell events) apply the same
// restrictive rules.
var installedApproval struct {
	sync.RWMutex
	f sharedagentic.ApprovalPolicyFunc
}

func setInstalledApprovalPolicy(f sharedagentic.ApprovalPolicyFunc) {
	installedApproval.Lock()
	installedApproval.f = f
	installedApproval.Unlock()
}

func installedApprovalPolicy() sharedagentic.ApprovalPolicyFunc {
	installedApproval.RLock()
	defer installedApproval.RUnlock()
	return installedApproval.f
}

// approvalPolicyFunc composes the approval decision: the workspace's pre-tool
// hooks (gap G8) first, then policy.yaml. A pre-tool hook that blocks — or a
// hooks.yaml that does not parse — forces the call to the approval gate, which
// nothing auto-approves past (decideApproval's forceGate): restrictive wins.
func (w *WorkspaceActor) approvalPolicyFunc() sharedagentic.ApprovalPolicyFunc {
	// Always installed: with no policy file loaded, pol is nil and
	// EvaluateToolApproval still applies its built-in gates (the company write
	// tools, CD5 C-C2) and otherwise answers the default, which is what no
	// hook at all would do.
	var pol *policy.Policy
	if w.policy != nil && w.policy.Loaded {
		pol = w.policy
	}
	base := sharedagentic.ApprovalPolicyFunc(func(toolName string, input json.RawMessage) (sharedagentic.PolicyDecision, string) {
		act, id := pol.EvaluateToolApproval(toolName, input)
		switch act {
		case policy.ApprovalAuto:
			return sharedagentic.PolicyAutoApprove, id
		case policy.ApprovalGate:
			return sharedagentic.PolicyGate, id
		default:
			return sharedagentic.PolicyDefault, ""
		}
	})
	gate := w.preToolHookGate()
	if gate == nil {
		return base
	}
	return func(toolName string, input json.RawMessage) (sharedagentic.PolicyDecision, string) {
		if gate(toolName, input) {
			return sharedagentic.PolicyGate, "hooks.pre-tool"
		}
		return base(toolName, input)
	}
}

// policyBlocked reports whether governed execution must be refused because the
// policy (project file, or a configured org file) failed to load.
//
// Design 013 §1 makes this non-negotiable: a rule set that does not parse is
// not "no rules", it is an unknown posture, and rysh must not run agents under
// an unknown posture. Only the LLM-executing paths are blocked — shell input
// and ## commands stay live so the operator can repair the file in place and
// run ##policy reload without killing the session.
func (w *WorkspaceActor) policyBlocked() bool {
	return w.policy != nil && w.policy.Err != nil
}

// notifyPolicyBlocked tells the pane why its input was refused.
func (w *WorkspaceActor) notifyPolicyBlocked(paneID string) {
	path := ""
	if w.policy != nil {
		path = w.policy.Path
	}
	if path == "" {
		path = ".rysh/policy.yaml"
	}
	_ = w.pub.SendPaneRyshOutput(paneID, fmt.Sprintf(
		"policy: BLOCKED — %s failed to load, so the governance posture is unknown.\n"+
			"  %v\n"+
			"  Agent and prompt execution are refused (fail-closed, design 013).\n"+
			"  Fix the file, then run: ##policy reload\n",
		path, w.policy.Err))
}

// applyPolicy re-applies the enforceable parts of a (re)loaded policy: budget
// ceilings to the usage ledger and the proxy-required flag. Bash-allow/deny and
// approval auto-approve/always-gate are applied separately in syncPolicyGate →
// installApprovalPolicy (they must also apply on initial load, not just
// ##policy reload).
func (w *WorkspaceActor) applyPolicy(out *strings.Builder) {
	for id, ceiling := range w.policy.BudgetCeilings {
		_ = w.pub.Send(msg.UsageInboxSubject(), &msg.MsgUsageBudgetSet{PaneID: id, CeilingTokens: ceiling})
	}
	if w.policy.ProxyRequired && w.proxyServer == nil {
		w.startProxy()
		if w.proxyServer != nil {
			fmt.Fprintf(out, "policy: proxy required — started at %s\n", w.proxyServer.BaseURL())
		}
	}
}

// publishFSRules resolves the fs: rules (design 068) against the workspace root
// — the parent of the rysh dir holding policy.yaml — and publishes them for
// rysh's file tools, file browse, the bash pre-check and the sandbox (#13). No
// fs section on either file publishes nil: today's behaviour, unchanged.
// Process-wide like the fail-closed gate, so in farm mode the last workspace to
// (re)load wins.
func (w *WorkspaceActor) publishFSRules() {
	if w.policy == nil {
		policy.SetActiveFS(nil)
		return
	}
	r := w.policy.ResolveFS(filepath.Dir(w.cfg.RyshDir))
	policy.SetActiveFS(r)
	w.publishSandboxRules(r)
}

// publishSandboxRules writes this workspace's fs rules for the sandbox (design
// 066): `rysh exec-clean --sandbox` runs in the pane, not in this process, and
// reads them from <rysh>/sandbox/fs-rules.json. Per rysh dir, so farm mode's
// last-loaded-wins global does not leak one workspace's rules into another's
// sandbox. A failed write removes the file, and a sandboxed agent then refuses
// to start; nothing else depends on it.
func (w *WorkspaceActor) publishSandboxRules(r *policy.FSRules) {
	if strings.TrimSpace(w.cfg.RyshDir) == "" {
		return
	}
	if err := sandbox.WriteRules(w.cfg.RyshDir, sandbox.RulesFromFS(r)); err != nil {
		slog.Warn("sandbox: cannot publish the policy path rules; sandboxed agents will refuse to start",
			"path", sandbox.RulesPath(w.cfg.RyshDir), "err", err)
	}
}
