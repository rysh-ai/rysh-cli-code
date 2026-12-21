// SPDX-License-Identifier: Apache-2.0

package importer

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/rysh-ai/rysh-cli-code/internal/progname"
	"github.com/rysh-ai/rysh-cli-code/internal/workspacecfg"
)

// ConductorInput is everything `rysh import conductor` reads. The command
// reads it from disk (and from git); ParseConductor reads nothing else.
type ConductorInput struct {
	Root          string // the repository's main checkout, absolute
	Worktrees     []byte // `git worktree list --porcelain`, run in Root
	WorkspacesDir string // where the workspaces are; "" = Conductor's defaults
	ConductorJSON []byte // Root/conductor.json (legacy), nil when absent
	Settings      []byte // Root/.conductor/settings.toml, nil when absent
	SettingsLocal []byte // Root/.conductor/settings.local.toml, nil when absent
	// UserSettings is ~/.conductor/settings.toml: Conductor's own defaults
	// for every repository that does not set them. Managed is
	// ~/.conductor/settings.managed.toml, an organization's settings, which
	// win over every other layer. nil when absent.
	UserSettings    []byte
	ManagedSettings []byte
	// DefaultBranch is the branch Conductor targets (origin's HEAD), exported
	// as CONDUCTOR_DEFAULT_BRANCH; "" falls back to the main checkout's branch.
	DefaultBranch string
	// WorkspaceYAML is Root/.rysh/workspace.yaml (nil when absent), and
	// SetupHere says the import writes into Root, so it may write the
	// workspace setup (CM-3, as t3code).
	WorkspaceYAML []byte
	SetupHere     bool
}

// ConductorSetupScript is the workspace setup script `rysh import conductor`
// writes from Conductor's setup script; .rysh/workspace.yaml names it.
const ConductorSetupScript = ".rysh/conductor-setup.sh"

// conductorScripts is what an import uses of Conductor's settings, merged
// over the settings layers.
type conductorScripts struct {
	setup, archive, runMode string
	run                     []conductorRun
	runSet                  bool // a layer set scripts.run; it replaces the lower layers' runs
	previews                []conductorPreview
	previewSet              bool
	env                     map[string]string // variable name -> the file that set it; values are never kept
	cloudEnv                map[string]bool   // variables for cloud workspaces only
	envFiles                []string
	other                   map[string][]string // file -> settings this import has no use for
}

type conductorRun struct {
	id, command, cwd string
	args             []string
	isDefault, hide  bool
	cloudOnly        bool
}

type conductorPreview struct{ name, url string }

type conductorWorkspace struct {
	name, path, branch string
	label              string // the pane name's stem: name, or "name (legacy)" when two share it
	legacy             bool   // under <repo>/.conductor/, where older Conductor versions put them
}

// conductorLanesPerTab caps a tab's width: past it, workspaces go on to the
// next tab ("conductor <repo> (2)"), so ten workspaces are not ten thin lanes.
const conductorLanesPerTab = 6

// conductorPortBase is the first CONDUCTOR_PORT this import hands out; each
// workspace gets the next block of 10, as Conductor gives each one 10 ports.
const conductorPortBase = 55100

// ParseConductor builds a plan from a repository's local Conductor
// workspaces: the git worktrees Conductor keeps under
// ~/conductor/workspaces/<repo>/ (or, in older versions, <repo>/.conductor/).
// The repository becomes one tab and each workspace a lane: a shell pane in
// the workspace, then one pane per run script from the repository's Conductor
// settings. Every pane gets the CONDUCTOR_* variables Conductor gives a
// workspace's terminals and scripts, its own CONDUCTOR_PORT block included:
// a script that reads the port from a file of its own (a dev.sh, a
// mise.toml) needs it as much as one that names it in its command.
// Setup and archive scripts are reported, never run.
func ParseConductor(in ConductorInput, home string) (*Plan, error) {
	name := filepath.Base(in.Root)
	p := &Plan{
		Source: "conductor",
		Name:   name,
		Inputs: []string{homePath(in.Root, home) + " (git worktree list)"},
	}
	scripts, err := conductorSettings(in, home, p)
	if err != nil {
		return nil, err
	}

	var dirs []string
	if in.WorkspacesDir != "" {
		dirs = []string{in.WorkspacesDir}
	} else {
		dirs = []string{filepath.Join(home, "conductor", "workspaces"), filepath.Join(in.Root, ".conductor")}
	}
	workspaces := conductorWorkspaces(in.Worktrees, in.Root, dirs, home, p)
	if len(workspaces) == 0 && scripts.setup != "" && in.SetupHere {
		// CM-6: a fresh clone has the settings and no workspaces yet; the setup
		// script is still worth having for the task workspaces rysh makes.
		keep := p.Notes[:0]
		for _, n := range p.Notes {
			if !strings.HasPrefix(n, "setup script ") {
				keep = append(keep, n)
			}
		}
		p.Notes = keep
		p.note("no Conductor workspaces among the git worktrees of %s, so no panes; only the setup script was imported", homePath(in.Root, home))
		conductorSetup(p, in, scripts.setup)
		return p, nil
	}
	if len(workspaces) == 0 {
		var where []string
		for _, d := range dirs {
			where = append(where, homePath(d, home)+"/")
		}
		return nil, fmt.Errorf("no Conductor workspaces among the git worktrees of %s (looked under %s); if Conductor keeps them elsewhere, name that folder: %s",
			homePath(in.Root, home), strings.Join(where, " and "), progname.Rewrite("rysh import conductor --workspaces DIR"))
	}
	defaultBranch := in.DefaultBranch
	if defaultBranch == "" {
		defaultBranch = conductorMainBranch(in.Worktrees, in.Root)
	}

	// Conductor always sets CONDUCTOR_PORT, so every run pane gets one: a run
	// script may call a file that reads it without naming it (CM-1).
	concurrent := scripts.runMode != "nonconcurrent"
	if !concurrent {
		for _, r := range scripts.run {
			p.note("run_mode is nonconcurrent (the workspaces share a port, a database or the like), so the %q run panes only set the CONDUCTOR_* variables; start one workspace at a time: type it in its run pane: %s", r.id, conductorRunText(r))
		}
	}

	var lanes []Lane
	var ports []string
	for i, ws := range workspaces {
		dir := homePath(ws.path, home)
		port := conductorPortBase + 10*i
		env := "export CONDUCTOR_WORKSPACE_NAME=" + shellQuote(ws.name) +
			" CONDUCTOR_WORKSPACE_PATH=" + cwdWord(dir) +
			" CONDUCTOR_ROOT_PATH=" + cwdWord(homePath(in.Root, home))
		if defaultBranch != "" {
			env += " CONDUCTOR_DEFAULT_BRANCH=" + shellQuote(defaultBranch)
		}
		env += fmt.Sprintf(" CONDUCTOR_IS_LOCAL=1 CONDUCTOR_PORT=%d", port)
		ports = append(ports, fmt.Sprintf("%s %d", ws.name, port))

		shell := ws.label
		if ws.branch != ws.name {
			shell += " (" + ws.branch + ")"
		}
		lane := Lane{Panes: []Pane{{Name: shell, Cwd: dir, Command: env}}}
		for _, r := range scripts.run {
			pane := Pane{Name: ws.label + " run " + r.id, Cwd: conductorRunCwd(dir, r, p), Command: env}
			if concurrent {
				pane.Command += " && " + conductorRunText(r)
			}
			lane.Panes = append(lane.Panes, pane)
		}
		lanes = append(lanes, lane)
	}
	for i := 0; i < len(lanes); i += conductorLanesPerTab {
		tab := Tab{Name: "conductor " + name}
		if i > 0 {
			tab.Name = fmt.Sprintf("conductor %s (%d)", name, i/conductorLanesPerTab+1)
		}
		tab.Lanes = lanes[i:min(i+conductorLanesPerTab, len(lanes))]
		p.Tabs = append(p.Tabs, tab)
	}
	if len(p.Tabs) > 1 {
		p.note("%d workspaces: %d lanes per tab, so %d tabs", len(lanes), conductorLanesPerTab, len(p.Tabs))
	}
	p.note("CONDUCTOR_PORT: Conductor gave each workspace its own block of 10 ports; this import gives %s, each through +9 (edit the script if they clash)", strings.Join(ports, ", "))
	for _, pv := range scripts.previews {
		var urls []string
		for i, ws := range workspaces {
			urls = append(urls, ws.name+" "+conductorPreviewURL(pv.url, conductorPortBase+10*i))
		}
		label := pv.name
		if label == "" {
			label = pv.url
		}
		p.note("preview URL %q is not opened for you (rysh has no preview browser); open it yourself: %s", label, strings.Join(urls, ", "))
	}
	if scripts.setup != "" {
		conductorSetup(p, in, scripts.setup)
	}
	return p, nil
}

// conductorSetup writes Conductor's setup script as the workspace setup rysh
// runs in each new task workspace, and names it in .rysh/workspace.yaml when
// there is none yet (CM-3). Only when the import writes into the repository:
// the setup lives there, and is run only once the repository is trusted.
func conductorSetup(p *Plan, in ConductorInput, setup string) {
	if !in.SetupHere {
		return
	}
	p.Setup = &SetupPlan{Path: ConductorSetupScript, Written: true,
		Commands: []SetupCommand{{Name: "setup", Command: setup}}}
	var b strings.Builder
	b.WriteString("#!/usr/bin/env bash\n")
	fmt.Fprintf(&b, "# Generated by `%s import conductor` from Conductor's setup script. rysh runs this file in\n", scriptBin())
	b.WriteString("# each new task workspace; Conductor's variables are set from rysh's.\n")
	b.WriteString("set -eo pipefail\n")
	b.WriteString("export CONDUCTOR_ROOT_PATH=\"${RYSH_ROOT_PATH:-}\"\n")
	b.WriteString("export CONDUCTOR_WORKSPACE_PATH=\"${RYSH_WORKSPACE_PATH:-$PWD}\"\n")
	b.WriteString("export CONDUCTOR_WORKSPACE_NAME=\"$(basename \"$CONDUCTOR_WORKSPACE_PATH\")\"\n")
	b.WriteString("export CONDUCTOR_IS_LOCAL=1\n\n")
	b.WriteString(strings.TrimRight(setup, "\n") + "\n")
	p.extra = append(p.extra, Change{Path: ConductorSetupScript, Data: []byte(b.String()), Mode: 0o755})
	switch {
	case in.WorkspaceYAML == nil:
		p.extra = append(p.extra, Change{Path: workspacecfg.File, Data: []byte(
			"# Written by `" + scriptBin() + " import conductor`: rysh runs the setup script in each new task\n" +
				"# workspace once this repository is trusted (##workspace trust).\n" +
				"setup: " + ConductorSetupScript + "\n")})
	default:
		if cfg, err := workspacecfg.Parse(in.WorkspaceYAML); err != nil || cfg.Setup != ConductorSetupScript {
			p.note("%s exists and was not changed; to use the setup script, give it this line (in place of any setup line it has): setup: %s", workspacecfg.File, ConductorSetupScript)
		}
	}
	p.note("setup: Conductor's setup script goes into %s, which rysh runs in each new task workspace; commit it and %s, then run ##workspace trust in the session. Nothing was run now", ConductorSetupScript, workspacecfg.File)
}

// conductorMainBranch is the main checkout's branch: the first worktree git
// lists is always the main one.
func conductorMainBranch(porcelain []byte, root string) string {
	inMain := false
	for _, line := range strings.Split(string(porcelain), "\n") {
		key, val, _ := strings.Cut(strings.TrimRight(line, "\r"), " ")
		switch key {
		case "worktree":
			inMain = slashPath(val) == slashPath(root)
		case "branch":
			if inMain {
				return strings.TrimPrefix(val, "refs/heads/")
			}
		}
	}
	return ""
}

// conductorPortExpr matches the forms Conductor documents for a workspace
// port in a preview URL: $CONDUCTOR_PORT, ${CONDUCTOR_PORT} and
// $((CONDUCTOR_PORT + n)).
var conductorPortExpr = regexp.MustCompile(`\$\(\(\s*CONDUCTOR_PORT\s*\+\s*([0-9]+)\s*\)\)|\$\{CONDUCTOR_PORT\}|\$CONDUCTOR_PORT\b`)

// conductorPreviewURL is a preview URL template with port as CONDUCTOR_PORT.
func conductorPreviewURL(tmpl string, port int) string {
	return conductorPortExpr.ReplaceAllStringFunc(tmpl, func(m string) string {
		sub := conductorPortExpr.FindStringSubmatch(m)
		off := 0
		if sub[1] != "" {
			off, _ = strconv.Atoi(sub[1])
		}
		return strconv.Itoa(port + off)
	})
}

// conductorRunCwd is where a run script's pane starts: options.cwd under the
// workspace. Conductor reads it relative to the workspace, so a path that
// leaves the workspace (absolute, ~, or climbing out with ..) is not followed:
// the pane starts in the workspace, and the preview says so.
func conductorRunCwd(dir string, r conductorRun, p *Plan) string {
	cwd := strings.TrimSpace(r.cwd)
	if cwd == "" {
		return dir
	}
	clean := filepath.ToSlash(filepath.Clean(cwd))
	// A rooted path (/tmp; on Windows also \tmp or C:x) leaves the workspace
	// on every OS; filepath.IsAbs alone misses "/tmp" on Windows (G10).
	rooted := strings.HasPrefix(clean, "/") || filepath.VolumeName(cwd) != ""
	if filepath.IsAbs(cwd) || rooted || strings.HasPrefix(cwd, "~") || strings.HasPrefix(cwd, "$") || clean == ".." || strings.HasPrefix(clean, "../") {
		p.note("run script %q: options.cwd %q is outside the workspace; the pane starts in the workspace", r.id, r.cwd)
		return dir
	}
	if clean == "." {
		return dir
	}
	return dir + "/" + clean
}

// conductorRunText is a run script as shell text: its command, then its
// args, each quoted.
func conductorRunText(r conductorRun) string {
	text := r.command
	for _, a := range r.args {
		text += " " + shellQuote(a)
	}
	return text
}

// conductorWorkspaces lists the worktrees under one of dirs, sorted by name.
// The main checkout is the project root, not a workspace.
//
// Paths are compared in slash form after filepath.Clean: git prints C:/… on
// Windows while filepath.Join gives C:\…, and a "/" suffix never matched a
// cleaned Windows path (G10 WIN-P run 20261123T123349Z, importer x10).
func conductorWorkspaces(porcelain []byte, root string, dirs []string, home string, p *Plan) []conductorWorkspace {
	root = slashPath(root)
	var under []string
	for _, d := range dirs {
		under = append(under, strings.TrimSuffix(slashPath(d), "/")+"/")
	}
	legacyDir := slashPath(filepath.Join(root, ".conductor")) + "/"
	var out []conductorWorkspace
	var cur *conductorWorkspace
	prunable := false
	flush := func() {
		if cur == nil {
			return
		}
		in := false
		for _, d := range under {
			if strings.HasPrefix(cur.path, d) {
				in = true
			}
		}
		switch {
		case cur.path == root:
		case !in:
			// CM-8 is Conductor's; t3code keeps its preview as it was.
			if p.Source != "conductor" {
				break
			}
			p.note("worktree %s is outside Conductor's workspace folders, so it was not imported; if Conductor keeps workspaces there, name that folder with --workspaces DIR", homePath(cur.path, home))
		case prunable:
			p.note("workspace %q was skipped: its folder %s is gone (git marks the worktree prunable)", cur.name, homePath(cur.path, home))
		default:
			if cur.branch == "" {
				cur.branch = "detached"
			}
			cur.legacy = strings.HasPrefix(cur.path, legacyDir)
			out = append(out, *cur)
		}
		cur, prunable = nil, false
	}
	for _, line := range strings.Split(string(porcelain), "\n") {
		key, val, _ := strings.Cut(strings.TrimRight(line, "\r"), " ")
		switch key {
		case "worktree":
			flush()
			path := slashPath(val)
			cur = &conductorWorkspace{name: filepath.Base(path), path: path}
		case "branch":
			if cur != nil {
				cur.branch = strings.TrimPrefix(val, "refs/heads/")
			}
		case "prunable":
			prunable = true
		case "":
			flush()
		}
	}
	flush()
	seen := map[string]int{}
	for _, ws := range out {
		seen[ws.name]++
	}
	for i := range out {
		out[i].label = out[i].name
		if out[i].legacy && seen[out[i].name] > 1 {
			out[i].label += " (legacy)"
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].label != out[j].label {
			return out[i].label < out[j].label
		}
		return out[i].path < out[j].path
	})
	return out
}

// conductorSettings layers the repository's Conductor settings the way
// Conductor reads them: ~/.conductor/settings.toml under the repository's
// .conductor/settings.toml (or, only when that is absent, the legacy
// conductor.json), .conductor/settings.local.toml over both, and
// ~/.conductor/settings.managed.toml over everything.
func conductorSettings(in ConductorInput, home string, p *Plan) (conductorScripts, error) {
	var s conductorScripts
	label := func(rel string) string { return homePath(filepath.Join(in.Root, rel), home) }
	userLabel := homePath(filepath.Join(home, ".conductor", "settings.toml"), home)
	managedLabel := homePath(filepath.Join(home, ".conductor", "settings.managed.toml"), home)
	layer := func(data []byte, file string, json bool) error {
		var l conductorScripts
		var err error
		if json {
			err = l.addJSON(data, file)
		} else {
			err = l.addTOML(data, file)
		}
		if err != nil {
			return err
		}
		s.over(l)
		p.Inputs = append(p.Inputs, file)
		return nil
	}
	if in.UserSettings != nil {
		if err := layer(in.UserSettings, userLabel, false); err != nil {
			return s, err
		}
	}
	switch {
	case in.Settings != nil:
		if err := layer(in.Settings, label(".conductor/settings.toml"), false); err != nil {
			return s, err
		}
		if in.ConductorJSON != nil {
			p.note("conductor.json was ignored: .conductor/settings.toml is present, and Conductor reads only that")
		}
	case in.ConductorJSON != nil:
		if err := layer(in.ConductorJSON, label("conductor.json"), true); err != nil {
			return s, err
		}
	}
	if in.SettingsLocal != nil {
		if err := layer(in.SettingsLocal, label(".conductor/settings.local.toml"), false); err != nil {
			return s, err
		}
	}
	if in.ManagedSettings != nil {
		if err := layer(in.ManagedSettings, managedLabel, false); err != nil {
			return s, err
		}
	}
	if in.UserSettings == nil && in.Settings == nil && in.ConductorJSON == nil && in.SettingsLocal == nil && in.ManagedSettings == nil {
		p.note("no Conductor settings file was found, so each workspace gets a shell pane and no run panes. Conductor 0.95 and later keep scripts and actions in the app, and Conductor no longer reads .conductor/settings.toml. To bring them over, write that file only for rysh to import: ask an agent in a Conductor workspace for it explicitly (Conductor's own prompt tells its agents not to write it), or copy the setup script, run actions and run mode from the repository's settings in Conductor by hand. Then import again")
	} else {
		p.note("Conductor 0.95 and later keep settings in the app, and Conductor no longer reads these files. If you changed scripts or actions in the app since, update .conductor/settings.toml only for rysh to import: ask an agent in a Conductor workspace for it explicitly, or copy the values from the repository's settings in Conductor by hand. Then import again")
	}

	if s.setup != "" {
		p.note("setup script %q was not run: the workspaces already exist; run it in a workspace's pane if it needs it again", s.setup)
	}
	if s.archive != "" {
		p.note("archive script %q was not imported: rysh has no archive step; run it yourself before you remove a workspace", s.archive)
	}
	var keep []conductorRun
	var hidden, cloud []string
	for _, r := range s.run {
		switch {
		case r.hide:
			hidden = append(hidden, fmt.Sprintf("%q", r.id))
		case r.cloudOnly:
			cloud = append(cloud, fmt.Sprintf("%q", r.id))
		default:
			keep = append(keep, r)
		}
	}
	if len(hidden) > 0 {
		p.note("run scripts hidden in Conductor get no pane: %s", strings.Join(hidden, ", "))
	}
	if len(cloud) > 0 {
		p.note("run scripts for cloud workspaces only get no pane: %s", strings.Join(cloud, ", "))
	}
	sort.SliceStable(keep, func(i, j int) bool {
		if keep[i].isDefault != keep[j].isDefault {
			return keep[i].isDefault
		}
		return keep[i].id < keep[j].id
	})
	s.run = keep

	// Conductor hands its environment variables to every workspace terminal
	// and script. Their values are never copied (design 065): the names are
	// listed, with how to give them to rysh.
	for _, n := range conductorKeys(s.env) {
		p.Secrets = append(p.Secrets, Secret{
			Name:  n,
			Where: "Conductor environment_variables in " + s.env[n],
			How:   "Conductor set it in every workspace terminal and script; export it in the shell that starts rysh, or add it with: ##secret new " + n + " <value>",
		})
	}
	if len(s.cloudEnv) > 0 {
		p.note("environment variables for cloud workspaces only were skipped: %s", strings.Join(conductorKeys(s.cloudEnv), ", "))
	}
	if len(s.envFiles) > 0 {
		p.note("Conductor loaded variables from %s into every workspace terminal and script; rysh does not read env files: load one in a pane with  set -a; . ./FILE; set +a", strings.Join(s.envFiles, ", "))
	}
	for _, file := range conductorKeys(s.other) {
		keys := s.other[file]
		p.note("settings in %s with no rysh equivalent were not imported: %s", file, strings.Join(keys, ", "))
		for _, k := range keys {
			if k == "prompts" {
				p.note("Conductor prompts (%s) were not imported: rysh agents read AGENTS.md and CLAUDE.md, so put lasting instructions there", file)
			}
		}
	}
	return s, nil
}

// over lays l over s: what l sets wins, what it leaves out stays.
func (s *conductorScripts) over(l conductorScripts) {
	if l.setup != "" {
		s.setup = l.setup
	}
	if l.archive != "" {
		s.archive = l.archive
	}
	if l.runMode != "" {
		s.runMode = l.runMode
	}
	if l.runSet {
		s.run, s.runSet = l.run, true
	}
	if l.previewSet {
		s.previews, s.previewSet = l.previews, true
	}
	for k, v := range l.env {
		if s.env == nil {
			s.env = map[string]string{}
		}
		s.env[k] = v
	}
	for k := range l.cloudEnv {
		if s.cloudEnv == nil {
			s.cloudEnv = map[string]bool{}
		}
		s.cloudEnv[k] = true
	}
	for _, f := range l.envFiles {
		if !slices.Contains(s.envFiles, f) {
			s.envFiles = append(s.envFiles, f)
		}
	}
	for k, v := range l.other {
		if s.other == nil {
			s.other = map[string][]string{}
		}
		s.other[k] = v
	}
}

// addJSON reads the legacy conductor.json.
func (s *conductorScripts) addJSON(data []byte, file string) error {
	var cfg map[string]json.RawMessage
	if err := json.Unmarshal(data, &cfg); err != nil {
		return fmt.Errorf("parse conductor.json: %w", err)
	}
	var scripts struct {
		Setup   string `json:"setup"`
		Run     string `json:"run"`
		Archive string `json:"archive"`
	}
	if raw, ok := cfg["scripts"]; ok {
		if err := json.Unmarshal(raw, &scripts); err != nil {
			return fmt.Errorf("parse conductor.json: scripts: %w", err)
		}
	}
	if raw, ok := cfg["runScriptMode"]; ok {
		if err := json.Unmarshal(raw, &s.runMode); err != nil {
			return fmt.Errorf("parse conductor.json: runScriptMode: %w", err)
		}
	}
	s.setup, s.archive = scripts.Setup, scripts.Archive
	if scripts.Run != "" {
		s.run, s.runSet = []conductorRun{{id: "run", command: scripts.Run}}, true
	}
	for _, k := range conductorKeys(cfg) {
		if k != "scripts" && k != "runScriptMode" && k != "$schema" {
			s.addOther(file, k)
		}
	}
	return nil
}

func (s *conductorScripts) addOther(file, key string) {
	if s.other == nil {
		s.other = map[string][]string{}
	}
	s.other[file] = append(s.other[file], key)
}

// addTOML reads a Conductor settings*.toml file.
func (s *conductorScripts) addTOML(data []byte, file string) error {
	var cfg map[string]any
	if err := toml.Unmarshal(data, &cfg); err != nil {
		return fmt.Errorf("parse %s: %w", file, err)
	}
	for _, k := range conductorKeys(cfg) {
		switch k {
		case "$schema":
		case "scripts":
			sc, ok := cfg[k].(map[string]any)
			if !ok {
				return fmt.Errorf("%s: scripts is not a table", file)
			}
			if err := s.addTOMLScripts(sc, file); err != nil {
				return err
			}
		case "preview_urls":
			list, _ := cfg[k].([]any)
			s.previewSet = true
			for _, e := range list {
				t, _ := e.(map[string]any)
				pv := conductorPreview{}
				pv.name, _ = t["name"].(string)
				pv.url, _ = t["url"].(string)
				if pv.url != "" {
					s.previews = append(s.previews, pv)
				}
			}
		case "environment_variables":
			vars, _ := cfg[k].(map[string]any)
			for name, v := range vars {
				switch name {
				case "local", "cloud":
					sub, _ := v.(map[string]any)
					for n := range sub {
						if name == "local" {
							s.setEnv(n, file)
						} else {
							if s.cloudEnv == nil {
								s.cloudEnv = map[string]bool{}
							}
							s.cloudEnv[n] = true
						}
					}
				default:
					s.setEnv(name, file)
				}
			}
		case "environment_variable_files":
			s.envFiles = append(s.envFiles, asList(cfg[k])...)
		default:
			s.addOther(file, k)
		}
	}
	return nil
}

func (s *conductorScripts) setEnv(name, file string) {
	if s.env == nil {
		s.env = map[string]string{}
	}
	s.env[name] = file
}

// addTOMLScripts reads a settings file's [scripts] table.
func (s *conductorScripts) addTOMLScripts(sc map[string]any, file string) error {
	str := func(k string) string { v, _ := sc[k].(string); return v }
	s.setup, s.archive, s.runMode = str("setup"), str("archive"), str("run_mode")
	switch run := sc["run"].(type) {
	case nil:
	case string:
		s.run, s.runSet = []conductorRun{{id: "run", command: run}}, true
	case map[string]any:
		s.runSet = true
		for id, v := range run {
			t, _ := v.(map[string]any)
			r := conductorRun{id: id}
			r.command, _ = t["command"].(string)
			if strings.TrimSpace(r.command) == "" {
				return fmt.Errorf("%s: run script %q has no command", file, id)
			}
			r.args = asList(t["args"])
			if o, ok := t["options"].(map[string]any); ok {
				r.cwd, _ = o["cwd"].(string)
			}
			r.isDefault, _ = t["default"].(bool)
			r.hide, _ = t["hide"].(bool)
			if avail := asList(t["available_in"]); len(avail) > 0 {
				r.cloudOnly = true
				for _, a := range avail {
					if a == "local" || a == "both" {
						r.cloudOnly = false
					}
				}
			}
			s.run = append(s.run, r)
		}
		// A TOML table is a Go map: put the scripts in a fixed order before
		// anything (notes, panes) depends on it.
		sort.Slice(s.run, func(i, j int) bool { return s.run[i].id < s.run[j].id })
	default:
		return fmt.Errorf("%s: scripts.run is neither a command nor a table of run scripts", file)
	}
	return nil
}

func conductorKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// asList reads a TOML value that may be one string or a list of strings.
func asList(v any) []string {
	switch v := v.(type) {
	case string:
		return []string{v}
	case []any:
		var out []string
		for _, e := range v {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// slashPath cleans a path and writes it with forward slashes on every OS.
func slashPath(p string) string {
	return filepath.ToSlash(filepath.Clean(p))
}
