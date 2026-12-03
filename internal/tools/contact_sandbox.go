// SPDX-License-Identifier: Apache-2.0

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
)

// contact_sandbox.go — HF-2 (security-lead ledger 494). An agent driven by an outside contact (a humanoid,
// channel roles included) runs its LLM loop inside the daemon. Its tools must not run a command or write a file
// in the daemon's own context, where the daemon's OS user can reach every claude inbox socket, `tab-msg` and the
// session bus. So, for such an agent:
//
//   - bash runs through `rysh exec-clean --sandbox contact` (design 066): unix sockets and loopback closed, host
//     $HOME reads denied, the env scrubbed. No sandbox (no rysh binary, an unknown directory, a host without a
//     backend) means no command, never an unsandboxed one.
//   - every other tool that runs a command, writes a file, reads a host file, reaches a host-chosen URL or reads
//     the daemon's env is refused (contactRefused); bash in the sandbox is the confined way to the workspace.
//   - the few left are safe (contactSafe): they run nothing on the host and read nothing a contact may not see.
//
// DEFAULT-DENY (ledger 500 HF-2a): a contact agent's parent is ContactParent's filtered, parent-less copy of the
// scope chain, rebuilt for every prompt, so a tool this map does not name as safe (an mcp__ tool, an integration,
// a future tool) never reaches it. TestEveryParentToolIsClassifiedForContactAgents still asks for a class for
// every shared tool, so the choice is made on purpose.

const (
	contactSafe      = "safe"
	contactSandboxed = "sandboxed"
	contactRefused   = "refused"
)

var contactToolClasses = map[string]string{
	"bash": contactSandboxed,

	// run a command or write a file in the daemon's context
	"bash_background":     contactRefused,
	"bash_session":        contactRefused,
	"clipboard":           contactRefused,
	"edit":                contactRefused,
	"file_write":          contactRefused,
	"git_commit":          contactRefused,
	"memory_edit":         contactRefused,
	"monitor":             contactRefused,
	"project_notes":       contactRefused,
	"rysh_build_pipeline": contactRefused,
	"test_run":            contactRefused,
	// read host files (HF-2b), fetch a host-chosen URL (HF-2c), drive the browser (HF-2d), read the daemon env or
	// write the workspace memory later sessions load (HF-2f; a role's own memory store is its own tool)
	"browser_action": contactRefused,
	"env_read":       contactRefused,
	"file_read":      contactRefused,
	"glob":           contactRefused,
	"grep":           contactRefused,
	"memory":         contactRefused,
	"symbol_search":  contactRefused,
	"web_fetch":      contactRefused,

	// intercepted by the orchestrator (grounding_report, sub_agent: a sub-agent's registry is cloned from the
	// confined one, HF-2e), or a fixed external API with a query (web_search), or the agent's own tool list
	"grounding_report": contactSafe,
	"list_tools":       contactSafe,
	"sub_agent":        contactSafe,
	"web_search":       contactSafe,
}

// ContactToolClass is the class of a shared-registry tool for a contact-driven agent, or "" when unclassified.
func ContactToolClass(name string) string { return contactToolClasses[name] }

// ContactRefusedTools lists the tools a contact-driven agent may not run, sorted.
func ContactRefusedTools() []string {
	var out []string
	for n, c := range contactToolClasses {
		if c == contactRefused {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// ContactSandbox is where a contact-driven agent's bash runs: `Bin exec-clean --sandbox Profile --rysh-dir
// RyshDir --workspace Workspace -- …`.
type ContactSandbox struct {
	Bin, Profile, RyshDir, Workspace string
}

// argv is the exec-clean line for cmd, or why there is none (fail closed: never the bare command).
func (s ContactSandbox) argv(cmd ...string) ([]string, error) {
	switch {
	case s.Bin == "" || !filepath.IsAbs(s.Bin):
		return nil, fmt.Errorf("the rysh binary is unknown")
	case !sandbox.ValidName(s.Profile):
		return nil, fmt.Errorf("sandbox profile %q is not valid", s.Profile)
	case s.RyshDir == "" || !filepath.IsAbs(s.RyshDir):
		return nil, fmt.Errorf("the session's rysh directory is unknown")
	case s.Workspace == "" || !filepath.IsAbs(s.Workspace):
		return nil, fmt.Errorf("the workspace directory is unknown")
	case len(cmd) == 0:
		return nil, fmt.Errorf("no command")
	}
	return append([]string{s.Bin, "exec-clean", "--agent", "claude", "--sandbox", s.Profile,
		"--rysh-dir", s.RyshDir, "--workspace", s.Workspace, "--"}, cmd...), nil
}

// env is environ without the provider URL names: a contact bash runs no model, so it gets no loopback port at
// all (a loopback provider URL would open, or refuse, the governance proxy's port).
func (s ContactSandbox) env(environ []string) []string {
	drop := map[string]bool{}
	for _, n := range sandbox.ProviderURLNames() {
		drop[n] = true
	}
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		if name, _, _ := strings.Cut(kv, "="); !drop[name] {
			out = append(out, kv)
		}
	}
	return out
}

// ContactSandboxOf reports the sandbox ex runs its commands in, when ex is a contact-sandboxed tool.
func ContactSandboxOf(ex ToolExecutor) (ContactSandbox, bool) {
	if b, ok := ex.(*BashTool); ok && b.contact != nil {
		return *b.contact, true
	}
	return ContactSandbox{}, false
}

// ContactParent is chain filtered for a contact-driven agent: a new parent-less registry holding only chain's
// contactSafe tools, read from chain now. Everything else, named or not, is absent (default-deny).
func ContactParent(chain *ToolRegistry) *ToolRegistry {
	out := NewToolRegistry()
	if chain == nil {
		return out
	}
	for _, name := range chain.Names() {
		if contactToolClasses[name] != contactSafe {
			continue
		}
		if ex, ok := chain.Get(name); ok {
			out.Register(name, ex)
		}
	}
	return out
}

// ContactScope wraps a per-prompt scope resolver so the chain it returns reaches a contact agent only through
// ContactParent. A nil chain stays nil (the registry keeps its filtered parent).
func ContactScope(resolve func(string) *ToolRegistry) func(string) *ToolRegistry {
	return func(hint string) *ToolRegistry {
		if resolve == nil {
			return nil
		}
		if chain := resolve(hint); chain != nil {
			return ContactParent(chain)
		}
		return nil
	}
}

// ConfineForContact makes reg (a contact-driven agent's own registry, a child of ContactParent) safe: bash in
// sb, the known refused tools answered by refusals. shared is the unfiltered registry: the bash defaults and the
// refused tools' specs come from it.
func ConfineForContact(reg, shared *ToolRegistry, sb ContactSandbox) {
	for name, class := range contactToolClasses {
		var base ToolExecutor
		if shared != nil {
			base, _ = shared.Get(name)
		}
		switch class {
		case contactSandboxed: // bash
			b := &BashTool{workDir: sb.Workspace, timeout: 0}
			if parent, ok := base.(*BashTool); ok {
				b.timeout, b.blockedPatterns = parent.timeout, parent.blockedPatterns
			}
			sbCopy := sb
			b.contact = &sbCopy
			reg.Register(name, b)
		case contactRefused:
			if base == nil {
				continue // not in this session: absent from the filtered parent already
			}
			spec := base.Spec()
			spec.Description = "Not available here: this agent is driven by an outside contact. " + spec.Description
			reg.Register(name, contactRefusal{spec: spec})
		}
	}
}

// contactRefusal answers every call with a permission-denied refusal and runs nothing.
type contactRefusal struct{ spec ToolSpec }

func (r contactRefusal) Spec() ToolSpec { return r.spec }

// RequiresApproval is false: a refusal runs nothing, so there is nothing to approve.
func (r contactRefusal) RequiresApproval(json.RawMessage) bool { return false }

func (r contactRefusal) Execute(context.Context, json.RawMessage) (*ToolOutput, error) {
	return ErrOutputf(ErrKindPermissionDenied,
		"%s is not available to an agent driven by an outside contact (security policy); bash runs in a sandbox instead", r.spec.Name), nil
}
