// SPDX-License-Identifier: Apache-2.0

package actors

// workspace_managed.go — SC-E8 (design out/surpass-e8-design.md; security-lead
// GO ledger 441): the workspace policy's managed: section, read only from the
// org file (the central document from rysh.ai or a local policy.org_file),
// applied on every policy load. Names, never values, in every line it writes.

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/agentenv"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
)

// managedState is what the session last applied.
type managedState struct {
	rules policy.ManagedRules
	// announced is the last E8-2 line's key ("" = nothing managed yet).
	announced string
	// localModel is the config's own default model, kept while a policy
	// manages it, so it comes back when the policy stops managing it.
	localModel    string
	localModelSet bool
}

// managedLine is E8-2's session line for r at version, and its key: a new
// line is printed only when the key changes. ("", "") when nothing is managed
// and nothing was before.
func managedLine(prevKey string, r policy.ManagedRules, version string) (key, line string) {
	if !r.Active() {
		if prevKey == "" {
			return "", ""
		}
		return "", "[policy] the workspace policy no longer manages any setting\n"
	}
	key = strings.Join(r.Keys, ",") + "|" + r.Summary() + "|" + version
	if key == prevKey {
		return key, ""
	}
	return key, fmt.Sprintf("[policy] workspace policy %s now manages: %s\n", version, r.Summary())
}

// managedModelAllowed reports whether r lets a pane or the session use the
// model: any model when models_allowed is not set; else the registry name
// (<provider>/<name> or <name>) or the API model id must be listed.
func managedModelAllowed(r policy.ManagedRules, provider, name, apiModel string) bool {
	if r.ModelsAllowed == nil {
		return true
	}
	for _, m := range r.ModelsAllowed {
		if m == apiModel || m == name || m == provider+"/"+name {
			return true
		}
	}
	return false
}

// managedVersion names the policy that manages: the central document's
// version from rysh.ai, else the local org file.
func (w *WorkspaceActor) managedVersion() string {
	if w.ledger != nil {
		if v := w.ledger.PolicyVersion(); v != "" && w.centralPolicyPath != "" && strings.TrimSpace(w.cfg.Policy.OrgFile) == "" {
			return v
		}
	}
	return "(local org file)"
}

// syncManagedPolicy applies the managed: section of the loaded policy. A
// policy that failed to load keeps what was applied last: governed execution
// policyAppliedReport is what this daemon tells the server it applied (SC-E8
// design §2.2 item 4): "failed" when the policy did not load, else the central
// version ("v<n>"), else nothing yet.
func policyAppliedReport(p *policy.Policy, version string) string {
	if p != nil && p.Err != nil {
		return "failed"
	}
	return version
}

// reportPolicyApplied hands the ledger the version to report on its next
// policy pull, when the org policy is the central one.
func (w *WorkspaceActor) reportPolicyApplied() {
	if w.ledger == nil || w.centralPolicyPath == "" || strings.TrimSpace(w.cfg.Policy.OrgFile) != "" {
		return
	}
	if v := policyAppliedReport(w.policy, w.ledger.PolicyVersion()); v != "" {
		w.ledger.SetPolicyApplied(v)
	}
}

// is blocked by the fail-closed gate anyway.
func (w *WorkspaceActor) syncManagedPolicy() {
	r := w.policy.ManagedRules()
	if r.Err != nil {
		return
	}
	if r.ProjectIgnored {
		slog.Warn("policy: the project .rysh/policy.yaml has a managed: section; it is ignored (only the workspace's org policy manages settings)")
	}
	w.managed.rules = r
	// ROUTE: a model the policy pins is never routed away from (row 16122).
	if w.proxyServer != nil {
		w.proxyServer.SetRoutingPolicy(r.DefaultModel, r.ModelsAllowed)
	}

	// Pane environment: the in-process overlay for daemon-side runs, and the
	// file exec-clean reads in interactive panes. The file is named even if
	// writing it failed, so exec-clean fails closed rather than run unmanaged.
	file := filepath.Join(w.cfg.RyshDir, agentenv.ManagedEnvFile)
	if len(r.EnvSet) > 0 || len(r.EnvDeny) > 0 {
		m := agentenv.Managed{Set: r.EnvSet, Deny: r.EnvDeny}
		sum, err := agentenv.WriteManagedFileSum(file, m)
		if err != nil {
			slog.Error("policy: could not write the managed environment for agent panes; they will not start until it is written", "err", err)
		}
		m.File, m.SHA256 = file, sum
		agentenv.SetManaged(m)
	} else {
		agentenv.SetManaged(agentenv.Managed{})
		if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("policy: could not remove the old managed environment file", "err", err)
		}
	}

	// Default model for new panes.
	if !w.managed.localModelSet {
		w.managed.localModel, w.managed.localModelSet = w.cfg.DefaultModel, true
	}
	if r.DefaultModel != "" {
		w.cfg.DefaultModel = r.DefaultModel
	} else {
		w.cfg.DefaultModel = w.managed.localModel
	}

	// privacy.snat_locked: the session default is on, and a pane's own
	// override off is cleared; ##snat off is refused while it holds.
	if r.SNATLocked {
		if mgr := w.snatManager(); mgr != nil {
			mgr.SetEnabled(true)
			if w.pub != nil {
				for _, id := range w.collectAllPaneIDs() {
					// With the default on, only a pane's own override reads off.
					if sess := mgr.Session(id); !sess.Enabled() {
						sess.SetOverride(nil)
					}
				}
			}
		}
	}

	// privacy.shares: off ends this daemon's shares; new ones are refused
	// (handleShareCommand, autoShareFirstTab).
	if r.SharesOff && w.shareRegistryPID != nil {
		for id := range w.localShares {
			w.endShare(id)
		}
	}

	// E8-2: one line in every pane when what is managed changes.
	key, line := managedLine(w.managed.announced, r, w.managedVersion())
	w.managed.announced = key
	if line != "" && w.pub != nil {
		slog.Info("policy: managed settings changed", "keys", strings.Join(r.Keys, ","))
		for _, id := range w.collectAllPaneIDs() {
			_ = w.pub.SendPaneRyshOutput(id, line)
		}
	}
}

// renderManaged is ##policy's managed line: the version and the key names
// (env.set by name), never a value.
func (w *WorkspaceActor) renderManaged(out *strings.Builder) {
	r := w.policy.ManagedRules()
	if r.Active() {
		fmt.Fprintf(out, "managed: workspace policy %s manages %s\n", w.managedVersion(), r.Summary())
	}
	if r.ProjectIgnored {
		fmt.Fprintf(out, "managed: the managed: section in .rysh/policy.yaml is ignored (only the workspace's org policy manages settings)\n")
	}
}

// managedRefuses writes the refusal for a command the policy manages and
// reports true; what names the setting (e.g. "privacy.shares").
func (w *WorkspaceActor) managedRefuses(out *strings.Builder, what string) bool {
	fmt.Fprintf(out, "\n[policy] refused: %s is managed by your workspace policy %s\n", what, w.managedVersion())
	w.failRysh("%s is managed by your workspace policy", what)
	return true
}
