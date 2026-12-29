// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/promptlib"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
	"github.com/rysh-ai/rysh-cli-code/internal/worktree"
)

// workspace_prompts.go — PROMPT-LIB (root design 150). ##prompts lists, shows
// and uses the team prompt library (internal/promptlib). `use` renders a
// prompt and types it as one line into this pane, or --pane <ref>, by the
// ##ansa prompt route (ansaSendFromPane), so every ansa refusal applies.

// Refusal codes of promptsPrepare.
const (
	promptsErrRelayed  = "relayed"
	promptsErrAgent    = "agent_mismatch"
	promptsErrBadArgs  = "bad_args"
	promptsErrNoPrompt = "prompt"
)

const promptsHelpUse = "usage: ##prompts [list] [--json] | ##prompts show <name>[@v] | ##prompts use <name>[@v] [k=v ...] [--pane <ref>]"

// promptsUseRequest is what `##prompts use` decides on before anything is typed.
type promptsUseRequest struct {
	Ref        string
	Args       []string // k=v
	Relayed    bool
	TargetKind string // the target pane's agent.kind; "" when it has none
	Lib        promptlib.Lib
}

// promptsUseResult is the one-line text to type, or a refusal.
type promptsUseResult struct {
	Text   string
	Prompt promptlib.Prompt
	Code   string
	Err    error
}

func promptsRefuse(code string, err error) promptsUseResult {
	return promptsUseResult{Code: code, Err: err}
}

// promptsPrepare loads, pins and renders the prompt; it never types.
func promptsPrepare(req promptsUseRequest) promptsUseResult {
	if req.Relayed {
		return promptsRefuse(promptsErrRelayed, errors.New("##prompts use is refused in a command relayed from outside this session"))
	}
	vals := map[string]string{}
	for _, a := range req.Args {
		k, v, ok := strings.Cut(a, "=")
		if !ok || k == "" {
			return promptsRefuse(promptsErrBadArgs, fmt.Errorf("%q is not k=v", a))
		}
		if _, dup := vals[k]; dup {
			return promptsRefuse(promptsErrBadArgs, fmt.Errorf("%s is given twice", k))
		}
		vals[k] = v
	}
	p, err := req.Lib.Get(req.Ref)
	if err != nil {
		return promptsRefuse(promptsErrNoPrompt, err)
	}
	if p.Agent != "" && p.Agent != req.TargetKind {
		have := req.TargetKind
		if have == "" {
			have = "no agent"
		}
		return promptsRefuse(promptsErrAgent, fmt.Errorf("%s@%d is for %s panes; the target pane runs %s", p.Name, p.Version, p.Agent, have))
	}
	text, err := p.Render(vals)
	if err != nil {
		return promptsRefuse(promptsErrBadArgs, err)
	}
	return promptsUseResult{Text: promptlib.OneLine(text), Prompt: p}
}

// promptsListLines is the ##prompts list table.
func promptsListLines(ps []promptlib.Prompt) []string {
	out := []string{fmt.Sprintf("  %-22s %-5s %-9s %-20s %s", "NAME", "VER", "SOURCE", "VARS", "AGENT")}
	for _, p := range ps {
		vars, agent := strings.Join(p.Vars, ","), p.Agent
		if vars == "" {
			vars = "-"
		}
		if agent == "" {
			agent = "any"
		}
		line := fmt.Sprintf("  %-22s @%-4d %-9s %-20s %s", p.Name, p.Version, p.Source, vars, agent)
		if p.ShadowsBuiltin {
			line += "  (replaces built-in)"
		}
		out = append(out, line)
	}
	return out
}

// promptsShowText is the ##prompts show text, known secrets masked.
func promptsShowText(p promptlib.Prompt, known []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s@%d (%s %s)\n---\nname: %s\nversion: %d\n", p.Name, p.Version, p.Source, p.Path, p.Name, p.Version)
	if len(p.Vars) > 0 {
		fmt.Fprintf(&b, "vars: [%s]\n", strings.Join(p.Vars, ", "))
	}
	if p.Agent != "" {
		fmt.Fprintf(&b, "agent: %s\n", p.Agent)
	}
	b.WriteString("---\n")
	b.WriteString(p.Body)
	return tools.RedactSecrets(b.String(), known)
}

// promptsLib is the library seen from paneID: its cwd's repo, then
// ~/.rysh/prompts, then the built-ins.
func (w *WorkspaceActor) promptsLib(paneID string) promptlib.Lib {
	var l promptlib.Lib
	if cwd, _ := nativeAgentCwd(w.paneSnapshotByID(paneID)); cwd != "" {
		if root, err := worktree.RepoRoot(cwd); err == nil {
			l.RepoRoot = strings.TrimSpace(root)
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		l.TeamDir = filepath.Join(home, ".rysh", "prompts")
	}
	return l
}

// handlePromptsCommand is `##prompts list|show|use`.
func (w *WorkspaceActor) handlePromptsCommand(out *strings.Builder, paneID string, args []string) error {
	sub := "list"
	if len(args) > 0 {
		sub = args[0]
	}
	lib := w.promptsLib(paneID)
	switch sub {
	case "list", "ls", "--json":
		ps, errs := lib.List()
		for _, a := range args {
			if a == "--json" {
				type row struct {
					Name     string   `json:"name"`
					Version  int      `json:"version"`
					Source   string   `json:"source"`
					Vars     []string `json:"vars"`
					Agent    string   `json:"agent,omitempty"`
					Path     string   `json:"path"`
					Replaces bool     `json:"replaces_builtin,omitempty"`
				}
				rows := []row{}
				for _, p := range ps {
					rows = append(rows, row{p.Name, p.Version, p.Source, p.Vars, p.Agent, p.Path, p.ShadowsBuiltin})
				}
				b, _ := json.Marshal(rows)
				out.Write(b)
				out.WriteString("\n")
				return nil
			}
		}
		for _, l := range promptsListLines(ps) {
			fmt.Fprintln(out, l)
		}
		for _, err := range errs {
			fmt.Fprintf(out, "  skipped: %v\n", err)
		}
		return nil
	case "show":
		if len(args) != 2 {
			fmt.Fprintln(out, promptsHelpUse)
			w.failRyshUsage("##prompts show: needs one prompt name")
			return errors.New("##prompts show: needs one prompt name")
		}
		p, err := lib.Get(args[1])
		if err != nil {
			fmt.Fprintf(out, "##prompts: %v\n", err)
			w.failRysh("%v", err)
			return err
		}
		out.WriteString(promptsShowText(p, w.knownSecretValues()))
		return nil
	case "use":
		if len(args) < 2 {
			fmt.Fprintln(out, promptsHelpUse)
			w.failRyshUsage("##prompts use: needs a prompt name")
			return errors.New("##prompts use: needs a prompt name")
		}
		target := paneID
		var kv []string
		for i := 2; i < len(args); i++ {
			if args[i] == "--pane" {
				if i+1 >= len(args) {
					fmt.Fprintln(out, promptsHelpUse)
					w.failRyshUsage("##prompts use: --pane needs a pane")
					return errors.New("##prompts use: --pane needs a pane")
				}
				target = args[i+1]
				i++
				continue
			}
			kv = append(kv, args[i])
		}
		kind := ""
		if snap := w.paneSnapshotByID(w.resolvePaneID(strings.TrimPrefix(target, "@"))); snap != nil && snap.Meta != nil {
			kind = strings.TrimSpace(snap.Meta[metaAgentKind])
		}
		res := promptsPrepare(promptsUseRequest{Ref: args[1], Args: kv, Relayed: w.relayedRysh, TargetKind: kind, Lib: lib})
		if res.Code != "" {
			fmt.Fprintf(out, "##prompts: refused (%s): %v\n", res.Code, res.Err)
			w.failRysh("##prompts: %v", res.Err)
			return res.Err
		}
		fmt.Fprintf(out, "%s@%d (%s)\n", res.Prompt.Name, res.Prompt.Version, res.Prompt.Source)
		return w.ansaSendFromPane(out, paneID, target, msg.AnsaModePrompt, res.Text)
	}
	fmt.Fprintln(out, promptsHelpUse)
	w.failRyshUsage("##prompts: unknown subcommand %q", sub)
	return fmt.Errorf("##prompts: unknown subcommand %q", sub)
}
