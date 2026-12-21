// SPDX-License-Identifier: Apache-2.0

package main

// rysh import — bring another tool's setup into rysh (design 065).
//
//	rysh import tmux [file] [--session NAME]   live tmux sessions, or a tmuxinator/tmuxp file
//	rysh import zellij <layout.kdl>            a Zellij KDL layout
//	rysh import warp <file>                    a Warp launch configuration
//	rysh import iterm2 <file> [--arrangement]  an iTerm2 saved arrangement (XML plist)
//	rysh import mcp [file]                     .mcp.json (default) or a Claude Desktop config
//	rysh import claude [file]                  Claude Code permissions -> policy.yaml (stricter only)
//	rysh import conductor [repo] [--workspaces DIR]  local Conductor workspaces (git worktrees)
//	rysh import t3code [repo] [--workspaces DIR]     a repository's t3.json (T3 Code) and its worktrees
//	rysh import vibe-kanban [rows.json] [--project NAME]  Vibe Kanban tasks -> a ##task add script
//	rysh import cursor                         Cursor rules -> AGENTS.md section, .cursor/mcp.json -> .rysh/mcp.json
//	  [--apply | --dry-run] [--json] [--dir DIR]
//	rysh import --undo [--force] [--dir DIR]   restore the files the last import changed
//
// Without --apply (or with --dry-run, which says so explicitly) nothing is written: the plan is printed (or emitted as JSON
// with --json). --apply backs up every file it replaces before writing, and
// --undo restores that backup. Start commands are never run by the import;
// they land in a .rysh script the user runs with `rysh script`.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/importer"
	"github.com/rysh-ai/rysh-cli-code/internal/progname"
	"github.com/rysh-ai/rysh-cli-code/internal/safegit"
	"github.com/rysh-ai/rysh-cli-code/internal/workspacecfg"
)

// importDeps are the import's only links to the machine: the home directory
// (to show paths as $HOME/…), the tmux client, git (read-only: rev-parse
// and worktree list, run in dir) and sqlite3 (read-only, one fixed query of
// Vibe Kanban's database). Tests replace all four.
type importDeps struct {
	home string
	tmux func(args []string) (string, error)
	git  func(dir string, args []string) (string, error)
	// sqlite runs `sqlite3 -readonly -json db query` (design 065 IMPORT-PACK).
	sqlite func(db, query string) (string, error)
}

func defaultImportDeps() importDeps {
	home, _ := os.UserHomeDir()
	return importDeps{
		home: home,
		tmux: func(args []string) (string, error) {
			out, err := exec.Command("tmux", args...).Output()
			if err != nil {
				var ee *exec.ExitError
				if errors.As(err, &ee) && len(ee.Stderr) > 0 {
					return "", fmt.Errorf("tmux %s: %s", args[0], strings.TrimSpace(string(ee.Stderr)))
				}
				return "", fmt.Errorf("tmux %s: %w", args[0], err)
			}
			return string(out), nil
		},
		git: func(dir string, args []string) (string, error) {
			out, err := safegit.Command(context.Background(), append([]string{"-C", dir}, args...)...).Output()
			if err != nil {
				var ee *exec.ExitError
				if errors.As(err, &ee) && len(ee.Stderr) > 0 {
					return "", fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(string(ee.Stderr)))
				}
				return "", fmt.Errorf("git %s: %w", args[0], err)
			}
			return string(out), nil
		},
		sqlite: func(db, query string) (string, error) {
			out, err := exec.Command("sqlite3", "-readonly", "-json", db, query).Output()
			if err != nil {
				var ee *exec.ExitError
				if errors.As(err, &ee) && len(ee.Stderr) > 0 {
					return "", fmt.Errorf("sqlite3: %s", strings.TrimSpace(string(ee.Stderr)))
				}
				return "", fmt.Errorf("sqlite3 (needed to read Vibe Kanban's database; or pass an export file): %w", err)
			}
			return string(out), nil
		},
	}
}

func runImportCmd(args []string) error {
	return runImport(args, os.Stdout, defaultImportDeps())
}

const importUsage = `usage: rysh import tmux [file] [--session NAME] [--apply|--dry-run] [--json] [--dir DIR]
       rysh import zellij <layout.kdl> [--apply|--dry-run] [--json] [--dir DIR]
       rysh import warp <launch-config.yaml> [--apply|--dry-run] [--json] [--dir DIR]
       rysh import iterm2 <arrangement.plist> [--arrangement NAME] [--apply|--dry-run] [--json] [--dir DIR]
       rysh import mcp [.mcp.json | claude_desktop_config.json] [--apply|--dry-run] [--json] [--dir DIR]
       rysh import claude [settings.json] [--apply|--dry-run] [--json] [--dir DIR]
       rysh import conductor [repo-dir] [--workspaces DIR] [--apply|--dry-run] [--json] [--dir DIR]
       rysh import t3code [repo-dir] [--workspaces DIR] [--apply|--dry-run] [--json] [--dir DIR]
       rysh import vibe-kanban [rows.json] [--project NAME] [--apply|--dry-run] [--json] [--dir DIR]
       rysh import cursor [--apply|--dry-run] [--json] [--dir DIR]
       rysh import --undo [--force] [--dir DIR]`

func runImport(args []string, out io.Writer, deps importDeps) error {
	var (
		apply, asJSON, undo, force bool
		dryRun                     bool
		session, dir, arrangement  string
		workspaces, project        string
		pos                        []string
	)
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--apply":
			apply = true
		case "--dry-run":
			dryRun = true
		case "--json":
			asJSON = true
		case "--undo":
			undo = true
		case "--force":
			force = true
		case "--session", "--dir", "--arrangement", "--workspaces", "--project":
			if i+1 >= len(args) {
				return fmt.Errorf("%s needs a value\n%s", a, progname.Rewrite(importUsage))
			}
			switch a {
			case "--session":
				session = args[i+1]
			case "--arrangement":
				arrangement = args[i+1]
			case "--workspaces":
				workspaces = args[i+1]
			case "--project":
				project = args[i+1]
			default:
				dir = args[i+1]
			}
			i++
		case "-h", "--help":
			fmt.Fprintln(out, progname.Rewrite(importUsage))
			return nil
		default:
			if strings.HasPrefix(a, "-") {
				return fmt.Errorf("unknown flag %s\n%s", a, progname.Rewrite(importUsage))
			}
			pos = append(pos, a)
		}
	}
	root := dir
	if root == "" {
		root = mustGetwd()
	}

	if dryRun && (apply || undo) {
		return errors.New("--dry-run writes nothing; it cannot go with --apply or --undo")
	}
	if undo {
		if len(pos) > 0 || apply || asJSON {
			return errors.New(progname.Rewrite("rysh import --undo takes no source"))
		}
		undoFn := importer.Undo
		if force {
			undoFn = importer.UndoForce
		}
		m, err := undoFn(root)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "undid the %s import of %s:\n", m.Source, m.Created)
		for _, f := range m.Files {
			verb := "restored"
			if !f.Existed {
				verb = "removed "
			}
			fmt.Fprintf(out, "  %s %s\n", verb, f.Path)
		}
		return nil
	}
	if force {
		return errors.New("--force only applies to --undo")
	}
	if len(pos) == 0 {
		return errors.New(progname.Rewrite(importUsage))
	}

	plan, err := buildImportPlan(root, pos, session, arrangement, workspaces, project, deps)
	if err != nil {
		return err
	}
	plan.Context = importer.ContextFiles(root)

	if !apply {
		if asJSON {
			data, err := plan.JSON()
			if err != nil {
				return err
			}
			_, err = out.Write(data)
			return err
		}
		_, err := io.WriteString(out, plan.Render(progname.Rewrite))
		return err
	}

	changes := plan.Changes(root)
	m, err := importer.Apply(root, plan.Source, changes, time.Now())
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "imported from %s (backup: %s; undo with: %s)\n", plan.Source, m.Dir, progname.Rewrite("rysh import --undo"))
	for _, c := range changes {
		fmt.Fprintf(out, "  wrote %s\n", c.Path)
		if strings.HasSuffix(c.Path, ".rysh") && len(plan.Tasks) > 0 {
			fmt.Fprintf(out, "  add the tasks inside your session with: %s\n", progname.Rewrite("rysh script "+c.Path))
		} else if strings.HasSuffix(c.Path, ".rysh") {
			fmt.Fprintf(out, "  build the layout inside your session with: %s\n", progname.Rewrite("rysh script "+c.Path))
		}
	}
	for _, s := range plan.Secrets {
		fmt.Fprintf(out, "  %s (%s) was not imported: %s\n", s.Name, s.Where, s.HowTo())
	}
	return nil
}

// buildImportPlan reads the source named by pos[0].
func buildImportPlan(root string, pos []string, session, arrangement, workspaces, project string, deps importDeps) (*importer.Plan, error) {
	source := pos[0]
	if len(pos) > 2 {
		return nil, fmt.Errorf("too many arguments\n%s", progname.Rewrite(importUsage))
	}
	file := ""
	if len(pos) == 2 {
		file = pos[1]
	}
	readFile := func() ([]byte, error) {
		if file == "" {
			return nil, fmt.Errorf("rysh import %s needs a file\n%s", source, progname.Rewrite(importUsage))
		}
		return os.ReadFile(file)
	}
	if project != "" && source != "vibe-kanban" {
		return nil, errors.New("--project applies to vibe-kanban only")
	}
	if arrangement != "" && source != "iterm2" {
		return nil, errors.New("--arrangement applies to iterm2 only")
	}
	if session != "" && source != "tmux" {
		return nil, errors.New("--session applies to live tmux only")
	}
	if workspaces != "" && source != "conductor" && source != "t3code" {
		return nil, errors.New("--workspaces applies to conductor and t3code only")
	}
	var (
		plan *importer.Plan
		err  error
	)
	switch source {
	case "tmux":
		if file == "" {
			live, terr := deps.tmux(importer.TmuxListPanesArgs)
			if terr != nil {
				return nil, terr
			}
			plan, err = importer.ParseTmuxLive(live, deps.home, session)
			break
		}
		if session != "" {
			return nil, errors.New("--session applies to live tmux only, not to a file")
		}
		data, rerr := readFile()
		if rerr != nil {
			return nil, rerr
		}
		plan, err = importer.ParseTmuxConfig(data, deps.home)
		if err == nil {
			plan.Inputs = []string{importDisplayPath(file, deps.home)}
		}
	case "zellij":
		data, rerr := readFile()
		if rerr != nil {
			return nil, rerr
		}
		name := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
		plan, err = importer.ParseZellij(data, deps.home, name)
		if err == nil {
			plan.Inputs = []string{importDisplayPath(file, deps.home)}
		}
	case "warp", "iterm2":
		data, rerr := readFile()
		if rerr != nil {
			return nil, rerr
		}
		if source == "warp" {
			plan, err = importer.ParseWarp(data, deps.home)
		} else {
			plan, err = importer.ParseITerm2(data, deps.home, arrangement)
		}
		if err == nil {
			plan.Inputs = []string{importDisplayPath(file, deps.home)}
		}
	case "claude":
		var files []importer.NamedFile
		if file != "" {
			data, rerr := os.ReadFile(file)
			if rerr != nil {
				return nil, rerr
			}
			files = append(files, importer.NamedFile{Label: importDisplayPath(file, deps.home), Data: data})
		} else {
			for _, name := range []string{"settings.json", "settings.local.json"} {
				data, rerr := os.ReadFile(filepath.Join(root, ".claude", name))
				if os.IsNotExist(rerr) {
					continue
				}
				if rerr != nil {
					return nil, rerr
				}
				files = append(files, importer.NamedFile{Label: ".claude/" + name, Data: data})
			}
			if len(files) == 0 {
				return nil, fmt.Errorf("no .claude/settings.json or .claude/settings.local.json in %s; name a file: rysh import claude <settings.json>", importDisplayPath(root, deps.home))
			}
		}
		existing, rerr := os.ReadFile(filepath.Join(root, ".rysh", "policy.yaml"))
		if rerr != nil && !os.IsNotExist(rerr) {
			return nil, rerr
		}
		plan, err = importer.ParseClaude(files, existing)
	case "mcp":
		label := importDisplayPath(file, deps.home)
		if file == "" {
			file, label = filepath.Join(root, ".mcp.json"), ".mcp.json"
		}
		data, rerr := os.ReadFile(file)
		if rerr != nil {
			if os.IsNotExist(rerr) && len(pos) == 1 {
				return nil, fmt.Errorf("no .mcp.json in %s; name a file: rysh import mcp <file> (e.g. Claude Desktop's claude_desktop_config.json)", importDisplayPath(root, deps.home))
			}
			return nil, rerr
		}
		existing, rerr := os.ReadFile(filepath.Join(root, ".rysh", "mcp.json"))
		if rerr != nil && !os.IsNotExist(rerr) {
			return nil, rerr
		}
		plan, err = importer.ParseMCP(data, existing, label)
	case "conductor":
		if file == "" {
			file = root
		}
		in, cerr := conductorInput(file, workspaces, deps)
		if cerr != nil {
			return nil, cerr
		}
		// CM-3: the setup script is written only into the repository itself.
		if in.SetupHere = sameDir(root, in.Root); in.SetupHere {
			data, rerr := os.ReadFile(filepath.Join(in.Root, filepath.FromSlash(workspacecfg.File)))
			switch {
			case rerr == nil:
				if data == nil {
					data = []byte{}
				}
				in.WorkspaceYAML = data
			case !os.IsNotExist(rerr):
				return nil, rerr
			}
		}
		plan, err = importer.ParseConductor(in, deps.home)
	case "t3code":
		if file == "" {
			file = root
		}
		in, terr := t3codeInput(file, workspaces, root, deps)
		if terr != nil {
			return nil, terr
		}
		plan, err = importer.ParseT3Code(in, deps.home)
	case "vibe-kanban":
		var rows []byte
		label := ""
		if file != "" {
			if rows, err = os.ReadFile(file); err != nil {
				return nil, err
			}
			label = importDisplayPath(file, deps.home)
		} else {
			db := vibeKanbanDB(deps.home)
			out, serr := deps.sqlite(db, importer.VibeKanbanQuery)
			if serr != nil {
				return nil, fmt.Errorf("%s: %w", importDisplayPath(db, deps.home), serr)
			}
			rows, label = []byte(out), importDisplayPath(db, deps.home)
		}
		plan, err = importer.ParseVibeKanban(rows, label, project)
	case "cursor":
		if file != "" {
			return nil, errors.New(progname.Rewrite("rysh import cursor takes no file; it reads .cursor/ in the project (--dir)"))
		}
		in, cerr := cursorInput(root)
		if cerr != nil {
			return nil, cerr
		}
		plan, err = importer.ParseCursor(in)
	default:
		return nil, fmt.Errorf("unknown import source %q (have: tmux, zellij, warp, iterm2, mcp, claude, conductor, t3code, vibe-kanban, cursor)\n%s", source, progname.Rewrite(importUsage))
	}
	return plan, err
}

// conductorInput reads a repository's Conductor workspaces and settings.
// dir may be the main checkout or any of its worktrees: git's common dir
// names the main checkout either way. git is only asked, never told.
func conductorInput(dir, workspaces string, deps importDeps) (importer.ConductorInput, error) {
	var in importer.ConductorInput
	common, err := deps.git(dir, []string{"rev-parse", "--path-format=absolute", "--git-common-dir"})
	if err != nil {
		return in, fmt.Errorf("%s: %w", importDisplayPath(dir, deps.home), err)
	}
	common = strings.TrimSpace(common)
	if filepath.Base(common) != ".git" {
		return in, fmt.Errorf("%s: the repository has no main checkout (git dir %s); Conductor workspaces belong to a checked-out repository", importDisplayPath(dir, deps.home), importDisplayPath(common, deps.home))
	}
	in.Root = filepath.Dir(common)
	list, err := deps.git(in.Root, []string{"worktree", "list", "--porcelain"})
	if err != nil {
		return in, err
	}
	in.Worktrees = []byte(list)
	if workspaces != "" {
		if in.WorkspacesDir, err = filepath.Abs(workspaces); err != nil {
			return in, err
		}
	}
	type input struct {
		path string
		dst  *[]byte
	}
	files := []input{
		{filepath.Join(in.Root, "conductor.json"), &in.ConductorJSON},
		{filepath.Join(in.Root, ".conductor", "settings.toml"), &in.Settings},
		{filepath.Join(in.Root, ".conductor", "settings.local.toml"), &in.SettingsLocal},
	}
	if deps.home != "" {
		// Conductor's own layers: the user's defaults and an organization's
		// managed settings.
		files = append(files,
			input{filepath.Join(deps.home, ".conductor", "settings.toml"), &in.UserSettings},
			input{filepath.Join(deps.home, ".conductor", "settings.managed.toml"), &in.ManagedSettings})
	}
	// CONDUCTOR_DEFAULT_BRANCH is origin's HEAD. git keeps that symbolic ref
	// as a file of its own (never packed), so it is read, not asked of git.
	if head, rerr := os.ReadFile(filepath.Join(common, "refs", "remotes", "origin", "HEAD")); rerr == nil {
		ref := strings.TrimSpace(string(head))
		if after, ok := strings.CutPrefix(ref, "ref: refs/remotes/origin/"); ok {
			in.DefaultBranch = after
		}
	}
	for _, f := range files {
		data, rerr := os.ReadFile(f.path)
		if os.IsNotExist(rerr) {
			continue
		}
		if rerr != nil {
			return in, rerr
		}
		*f.dst = data
	}
	return in, nil
}

// t3codeInput reads a repository's t3.json and, with --workspaces, its git
// worktrees. dir may be the main checkout or any of its worktrees; root is
// where the import writes, and the workspace setup is written only when that
// is the repository itself. git is only asked, never told.
func t3codeInput(dir, workspaces, root string, deps importDeps) (importer.T3CodeInput, error) {
	var in importer.T3CodeInput
	common, err := deps.git(dir, []string{"rev-parse", "--path-format=absolute", "--git-common-dir"})
	if err != nil {
		return in, fmt.Errorf("%s: %w", importDisplayPath(dir, deps.home), err)
	}
	common = strings.TrimSpace(common)
	if filepath.Base(common) != ".git" {
		return in, fmt.Errorf("%s: the repository has no main checkout (git dir %s); t3.json belongs to a checked-out repository", importDisplayPath(dir, deps.home), importDisplayPath(common, deps.home))
	}
	in.Root = filepath.Dir(common)
	if in.T3JSON, err = os.ReadFile(filepath.Join(in.Root, "t3.json")); err != nil {
		if os.IsNotExist(err) {
			return in, fmt.Errorf("%s: no t3.json at the repository root", importDisplayPath(in.Root, deps.home))
		}
		return in, err
	}
	if workspaces != "" {
		if in.WorkspacesDir, err = filepath.Abs(workspaces); err != nil {
			return in, err
		}
		list, lerr := deps.git(in.Root, []string{"worktree", "list", "--porcelain"})
		if lerr != nil {
			return in, lerr
		}
		in.Worktrees = []byte(list)
	}
	in.SetupHere = sameDir(root, in.Root)
	if in.SetupHere {
		data, rerr := os.ReadFile(filepath.Join(in.Root, filepath.FromSlash(workspacecfg.File)))
		switch {
		case rerr == nil:
			if data == nil {
				data = []byte{}
			}
			in.WorkspaceYAML = data
		case !os.IsNotExist(rerr):
			return in, rerr
		}
	}
	return in, nil
}

// sameDir reports whether a and b are one directory, symlinks resolved.
func sameDir(a, b string) bool {
	ra, aerr := filepath.EvalSymlinks(a)
	rb, berr := filepath.EvalSymlinks(b)
	return aerr == nil && berr == nil && ra == rb
}

// importDisplayPath shows an input file as $HOME/… when it lives there.
func importDisplayPath(file, home string) string {
	if abs, err := filepath.Abs(file); err == nil {
		file = abs
	}
	if home != "" && strings.HasPrefix(file, home+string(filepath.Separator)) {
		return "$HOME/" + filepath.ToSlash(strings.TrimPrefix(file, home+string(filepath.Separator)))
	}
	return file
}

// vibeKanbanDB is Vibe Kanban's database: db.sqlite in its data directory,
// ProjectDirs::from("ai", "bloop", "vibe-kanban").data_dir(). Only this file
// is read; credentials.json beside it never is.
func vibeKanbanDB(home string) string {
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "ai.bloop.vibe-kanban", "db.sqlite")
	case "windows":
		if d := os.Getenv("APPDATA"); d != "" {
			return filepath.Join(d, "bloop", "vibe-kanban", "data", "db.sqlite")
		}
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" && filepath.IsAbs(d) {
		return filepath.Join(d, "vibe-kanban", "db.sqlite")
	}
	return filepath.Join(home, ".local", "share", "vibe-kanban", "db.sqlite")
}

// cursorInput reads a project's Cursor setup: .cursor/rules/*.mdc (sorted),
// .cursorrules, .cursor/mcp.json, and the files they are merged into. Rule
// files that are links or not regular files are skipped with an error.
func cursorInput(root string) (importer.CursorInput, error) {
	var in importer.CursorInput
	read := func(rel string) ([]byte, error) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		fi, err := os.Lstat(p)
		if os.IsNotExist(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file (a link or a folder); not read", rel)
		}
		return os.ReadFile(p)
	}
	mdc, err := filepath.Glob(filepath.Join(root, ".cursor", "rules", "*.mdc"))
	if err != nil {
		return in, err
	}
	sort.Strings(mdc)
	rels := []string{}
	for _, m := range mdc {
		rel, _ := filepath.Rel(root, m)
		rels = append(rels, filepath.ToSlash(rel))
	}
	for _, rel := range append(rels, ".cursorrules") {
		data, err := read(rel)
		if err != nil {
			return in, err
		}
		if data != nil {
			in.Rules = append(in.Rules, importer.NamedFile{Label: rel, Data: data})
		}
	}
	if in.MCP, err = read(".cursor/mcp.json"); err != nil {
		return in, err
	}
	in.MCPLabel = ".cursor/mcp.json"
	if in.MCPExisting, err = read(".rysh/mcp.json"); err != nil {
		return in, err
	}
	in.AgentsMD, err = read(importer.AgentsFile)
	return in, err
}
