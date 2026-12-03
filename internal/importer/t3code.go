// SPDX-License-Identifier: Apache-2.0

package importer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/rysh-ai/rysh-cli-code/internal/progname"
	"github.com/rysh-ai/rysh-cli-code/internal/workspacecfg"
)

// T3SetupScript is the workspace setup script `rysh import t3code` writes from
// t3.json's runOnWorktreeCreate scripts; .rysh/workspace.yaml names it.
const T3SetupScript = ".rysh/t3code-setup.sh"

// t3MaxScripts is T3 Code's own limit on t3.json's scripts.
const t3MaxScripts = 50

// T3CodeInput is everything `rysh import t3code` reads. The command reads it
// from disk (and from git); ParseT3Code reads nothing else.
type T3CodeInput struct {
	Root          string // the repository's main checkout, absolute
	Worktrees     []byte // `git worktree list --porcelain`, run in Root; read only with WorkspacesDir
	WorkspacesDir string // the folder T3 Code keeps this repository's worktrees in; "" = one lane at Root
	T3JSON        []byte // Root/t3.json
	WorkspaceYAML []byte // Root/.rysh/workspace.yaml, nil when absent
	SetupHere     bool   // the import writes into Root, so it may write the workspace setup
}

type t3Script struct {
	name, command string
	onCreate      bool
	onSettle      bool
}

// t3Why says, per t3.json key the import does not carry over, why not.
var t3Why = map[string]string{
	"iconPath":                   "rysh shows no project icon",
	"worktreeSubmodules":         "rysh task workspaces do not set up submodules; add the git submodule command to the setup script if you need it",
	"worktreeSparsePatternsPath": "rysh task workspaces are full checkouts",
	"worktreeLayout":             "rysh places its task workspaces itself",
	"ignoreRepositories":         "it only filters T3 Code's repository list",
	"icon":                       "rysh shows no action icons",
	"async":                      "setup commands run one after another; every other action has a pane of its own",
	"stopOnSettle":               "rysh does not stop a pane when an agent turn ends",
	"previewUrl":                 "rysh opens no preview; open the address yourself",
	"autoOpenPreview":            "rysh opens no preview; open the address yourself",
}

// Keys read from t3.json, in the order their notes are listed.
var (
	t3TopKeys    = []string{"iconPath", "worktreeSubmodules", "worktreeSparsePatternsPath", "worktreeLayout", "ignoreRepositories"}
	t3ScriptKeys = []string{"icon", "async", "stopOnSettle", "previewUrl", "autoOpenPreview"}
	t3TopUsed    = map[string]bool{"$schema": true, "defaultThreadEnvMode": true, "scripts": true}
	t3ScriptUsed = map[string]bool{"name": true, "command": true, "runOnWorktreeCreate": true, "runOnSettle": true}
)

// ParseT3Code builds a plan from a repository's t3.json (T3 Code's project
// settings). The repository becomes one tab: one lane per worktree under
// WorkspacesDir (or one lane at the root without it), each a shell pane and
// then one pane per action. The runOnWorktreeCreate actions become rysh's
// workspace setup script; nothing is run.
func ParseT3Code(in T3CodeInput, home string) (*Plan, error) {
	name := filepath.Base(in.Root)
	p := &Plan{
		Source: "t3code",
		Name:   name,
		Inputs: []string{homePath(filepath.Join(in.Root, "t3.json"), home)},
	}
	top, scripts, err := t3Parse(in.T3JSON)
	if err != nil {
		return nil, err
	}
	mode := ""
	if raw, ok := top["defaultThreadEnvMode"]; ok && json.Unmarshal(raw, &mode) != nil {
		return nil, fmt.Errorf("t3.json: defaultThreadEnvMode is not a string")
	}
	t3NotImported(p, top, scripts)

	type laneDir struct{ label, branch, dir string }
	var dirs []laneDir
	if in.WorkspacesDir != "" {
		p.Inputs = append(p.Inputs, homePath(in.Root, home)+" (git worktree list)")
		for _, ws := range conductorWorkspaces(in.Worktrees, in.Root, []string{in.WorkspacesDir}, home, p) {
			dirs = append(dirs, laneDir{t3Label(ws.label), ws.branch, homePath(ws.path, home)})
		}
		if len(dirs) == 0 {
			return nil, fmt.Errorf("no worktrees under %s/ among the git worktrees of %s; name the folder T3 Code keeps this repository's worktrees in: %s",
				homePath(in.WorkspacesDir, home), homePath(in.Root, home), progname.Rewrite("rysh import t3code --workspaces DIR"))
		}
	} else {
		dirs = []laneDir{{label: t3Label(name), dir: homePath(in.Root, home)}}
		if mode == "worktree" {
			p.note("%s", progname.Rewrite("defaultThreadEnvMode is worktree: T3 Code runs its threads in git worktrees, and this import made one lane at the repository root; for one lane per worktree, name the folder T3 Code keeps them in: rysh import t3code --workspaces DIR"))
		}
	}
	if mode != "" && mode != "local" && mode != "worktree" {
		p.note("defaultThreadEnvMode %q is not local or worktree; it was ignored", mode)
	}

	var setup, panes []t3Script
	for _, s := range scripts {
		switch {
		case s.onCreate:
			setup = append(setup, s.t3Script)
		case s.onSettle:
			p.note("not imported: runOnSettle: T3 Code runs %q (%q) when an agent turn ends; rysh's workspace file has no step for it, so it got no pane: run it yourself when you need it", s.name, s.command)
		case !t3Typeable(s.command):
			p.note("not imported: action %q has a command with a line break or a control character, which cannot be typed into a pane; put it in a script file and point the command at that file", s.name)
		default:
			panes = append(panes, s.t3Script)
		}
	}

	var lanes []Lane
	for _, d := range dirs {
		shell := Pane{Name: d.label, Cwd: d.dir}
		if d.branch != "" {
			shell.Name += " (" + d.branch + ")"
		}
		lane := Lane{Panes: []Pane{shell}}
		for _, s := range panes {
			lane.Panes = append(lane.Panes, Pane{Name: d.label + " " + t3Label(s.name), Cwd: d.dir, Command: s.command})
		}
		lanes = append(lanes, lane)
	}
	for i := 0; i < len(lanes); i += conductorLanesPerTab {
		tab := Tab{Name: "t3code " + t3Label(name)}
		if i > 0 {
			tab.Name = fmt.Sprintf("t3code %s (%d)", t3Label(name), i/conductorLanesPerTab+1)
		}
		tab.Lanes = lanes[i:min(i+conductorLanesPerTab, len(lanes))]
		p.Tabs = append(p.Tabs, tab)
	}
	if len(p.Tabs) > 1 {
		p.note("%d worktrees: %d lanes per tab, so %d tabs", len(lanes), conductorLanesPerTab, len(p.Tabs))
	}

	if len(setup) > 0 {
		t3Setup(p, in, setup, home)
	}
	return p, nil
}

// t3Parse reads t3.json: its top-level keys and its scripts, in file order.
func t3Parse(data []byte) (map[string]json.RawMessage, []t3ScriptRaw, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return nil, nil, fmt.Errorf("t3.json: %w", err)
	}
	var raws []map[string]json.RawMessage
	if raw, ok := top["scripts"]; ok {
		if err := json.Unmarshal(raw, &raws); err != nil {
			return nil, nil, fmt.Errorf("t3.json: scripts is not a list of actions")
		}
	}
	if len(raws) > t3MaxScripts {
		return nil, nil, fmt.Errorf("t3.json lists %d scripts; T3 Code allows at most %d", len(raws), t3MaxScripts)
	}
	var out []t3ScriptRaw
	for i, raw := range raws {
		s := t3ScriptRaw{keys: raw}
		s.name = fmt.Sprintf("script %d", i+1)
		if v, ok := raw["name"]; ok {
			if json.Unmarshal(v, &s.name) != nil || strings.TrimSpace(s.name) == "" {
				return nil, nil, fmt.Errorf("t3.json: script %d: name is not a non-empty string", i+1)
			}
		}
		if json.Unmarshal(raw["command"], &s.command) != nil || strings.TrimSpace(s.command) == "" {
			return nil, nil, fmt.Errorf("t3.json: script %q has no command", s.name)
		}
		// TS-3: a bidi control makes a command read differently from what runs.
		for _, r := range s.command {
			if unicode.Is(unicode.Bidi_Control, r) {
				return nil, nil, fmt.Errorf("t3.json: script %q: its command has the bidi control character %U, which can make it read differently from what runs; this import refuses it", s.name, r)
			}
		}
		for key, dst := range map[string]*bool{"runOnWorktreeCreate": &s.onCreate, "runOnSettle": &s.onSettle} {
			if v, ok := raw[key]; ok && json.Unmarshal(v, dst) != nil {
				return nil, nil, fmt.Errorf("t3.json: script %q: %s is not true or false", s.name, key)
			}
		}
		out = append(out, s)
	}
	return top, out, nil
}

type t3ScriptRaw struct {
	t3Script
	keys map[string]json.RawMessage
}

// t3NotImported notes every t3.json key the import does not carry over: the
// known ones with why, then the unknown ones. Values are never shown.
func t3NotImported(p *Plan, top map[string]json.RawMessage, scripts []t3ScriptRaw) {
	for _, k := range t3TopKeys {
		if _, ok := top[k]; ok {
			p.note("not imported: %s: %s", k, t3Why[k])
		}
	}
	var unknown []string
	for k := range top {
		if !t3TopUsed[k] && t3Why[k] == "" {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	for _, k := range unknown {
		p.note("not imported: %s: a t3.json key this import does not know", t3Label(k))
	}
	byKey := map[string][]string{}
	var keys []string
	for _, s := range scripts {
		for k := range s.keys {
			if t3ScriptUsed[k] {
				continue
			}
			if len(byKey[k]) == 0 {
				keys = append(keys, k)
			}
			byKey[k] = append(byKey[k], fmt.Sprintf("%q", s.name))
		}
	}
	sort.SliceStable(keys, func(i, j int) bool {
		return t3KeyRank(keys[i]) < t3KeyRank(keys[j]) || t3KeyRank(keys[i]) == t3KeyRank(keys[j]) && keys[i] < keys[j]
	})
	for _, k := range keys {
		why := t3Why[k]
		if why == "" {
			why = "an action key this import does not know"
		}
		p.note("not imported: %s (on %s): %s", t3Label(k), strings.Join(byKey[k], ", "), why)
	}
}

// t3KeyRank orders the known action keys as t3ScriptKeys lists them, unknown ones after.
func t3KeyRank(k string) int {
	for i, have := range t3ScriptKeys {
		if have == k {
			return i
		}
	}
	return len(t3ScriptKeys)
}

// t3Setup writes the runOnWorktreeCreate actions as the workspace setup
// script, and names it in .rysh/workspace.yaml when there is none yet.
func t3Setup(p *Plan, in T3CodeInput, setup []t3Script, home string) {
	var names []string
	for _, s := range setup {
		names = append(names, fmt.Sprintf("%q", s.name))
	}
	list := strings.Join(names, ", ")
	// TS-1: the preview shows every setup command exactly, written or not.
	p.Setup = &SetupPlan{Path: T3SetupScript, Written: in.SetupHere}
	for _, s := range setup {
		p.Setup.Commands = append(p.Setup.Commands, SetupCommand{Name: s.name, Command: s.command})
	}
	if !in.SetupHere {
		p.note("%s", progname.Rewrite(fmt.Sprintf("setup: the runOnWorktreeCreate actions %s were not written: rysh keeps the workspace setup in the repository, and this import writes somewhere else; run it inside the repository for that: cd %s && rysh import t3code", list, cwdWord(homePath(in.Root, home)))))
		return
	}
	p.extra = append(p.extra, Change{Path: T3SetupScript, Data: t3SetupScript(setup), Mode: 0o755})
	switch {
	case in.WorkspaceYAML == nil:
		p.extra = append(p.extra, Change{Path: workspacecfg.File, Data: []byte(
			"# Written by `" + scriptBin() + " import t3code`: rysh runs the setup script in each new task\n" +
				"# workspace once this repository is trusted (##workspace trust).\n" +
				"setup: " + T3SetupScript + "\n")})
	default:
		if cfg, err := workspacecfg.Parse(in.WorkspaceYAML); err != nil || cfg.Setup != T3SetupScript {
			p.note("%s exists and was not changed; to use the setup script, give it this line (in place of any setup line it has): setup: %s", workspacecfg.File, T3SetupScript)
		}
	}
	p.note("setup: the runOnWorktreeCreate actions %s go into %s, which rysh runs in each new task workspace; commit %s and %s, then run ##workspace trust in the session. Nothing was run now, and setup is not run for the worktrees that exist already", list, T3SetupScript, T3SetupScript, workspacecfg.File)
}

func t3SetupScript(setup []t3Script) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "#!/usr/bin/env bash\n")
	fmt.Fprintf(&b, "# Generated by `%s import t3code` from t3.json: the actions T3 Code runs when it\n", scriptBin())
	b.WriteString("# creates a worktree (runOnWorktreeCreate), in t3.json order. rysh runs this file in each\n")
	b.WriteString("# new task workspace (RYSH_ROOT_PATH is the main checkout).\n")
	b.WriteString("set -euo pipefail\n")
	for _, s := range setup {
		fmt.Fprintf(&b, "\n# %q\n%s\n", s.name, strings.TrimRight(s.command, "\n"))
	}
	return b.Bytes()
}

// t3Typeable reports whether a command can be typed into a pane as one line.
func t3Typeable(cmd string) bool {
	for _, r := range cmd {
		if unicode.IsControl(r) && r != '\t' {
			return false
		}
	}
	return true
}

// t3Label makes a t3.json name safe for a tab or pane name: control
// characters become spaces, runs of space collapse, and it is at most 40
// characters long.
func t3Label(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 40 {
		s = string(r[:40])
	}
	return s
}
