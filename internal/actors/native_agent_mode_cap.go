// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/policy"
	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
)

// MODE-CAP (T3-REST G1, rysh-0.2.30): two caps on how an agent pane runs.
// managed.agents.sandbox: required (the org file only) requires a sandbox in
// this workspace as sandbox.yaml's required: true does; and a child an agent
// pane starts never runs with less sandbox than that pane. The parent stamp
// is self-asserted (BC-1), so the org key is the hard half.

// orgSandboxRequiredBy is the refusal's reason when the org requires it.
const orgSandboxRequiredBy = "the org policy sets managed.agents.sandbox: required"

// orgSandboxFold folds the org policy into the workspace's sandbox settings.
// A policy that did not load is an error: whether a sandbox is required is
// then unknown, and unknown must not mean "no".
func orgSandboxFold(set sandbox.Settings, setErr error, r policy.ManagedRules) (sandbox.Settings, error) {
	if setErr != nil {
		return set, setErr
	}
	if r.Err != nil {
		return set, fmt.Errorf("cannot read the workspace policy: %v", r.Err)
	}
	if r.AgentsSandboxRequired {
		set.Required, set.RequiredBy = true, orgSandboxRequiredBy
	}
	return set, nil
}

// agentSandboxSettings are the workspace's sandbox settings with the org
// policy folded in. Every agent launch and restore reads these, never
// sandbox.LoadSettings alone.
func (w *WorkspaceActor) agentSandboxSettings() (sandbox.Settings, error) {
	set, err := sandbox.LoadSettings(w.cfg.RyshDir)
	p := w.policy
	if p == nil {
		p = w.loadPolicy()
	}
	return orgSandboxFold(set, err, p.ManagedRules())
}

// parentSandboxFold requires a sandbox for a child of a sandboxed agent pane;
// the child names its own profile, as any launch does. A reason already in
// force stays the one named.
func parentSandboxFold(set sandbox.Settings, parent string, parentMeta map[string]string) sandbox.Settings {
	if set.Required || parent == "" || strings.TrimSpace(parentMeta[metaAgentSandbox]) == "" {
		return set
	}
	set.Required, set.RequiredBy = true, "the parent agent pane "+parent+" runs sandboxed, and a child never runs with less"
	return set
}

// nativeAgentParentMeta is the parent pane's meta, nil when there is no
// parent or it is gone; an error when the pane list cannot be read (the
// caller fails closed).
func (w *WorkspaceActor) nativeAgentParentMeta(parent string) (map[string]string, error) {
	if parent == "" {
		return nil, nil
	}
	panes, err := w.ansaRouterFor().tr.Panes()
	if err != nil {
		return nil, fmt.Errorf("cannot read the parent pane %s: %v", parent, err)
	}
	for _, p := range panes {
		if p.ID == parent {
			return p.Meta, nil
		}
	}
	return nil, nil
}
