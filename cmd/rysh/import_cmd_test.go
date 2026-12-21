// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/importer"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// importTestEnv runs `rysh import` against a temp project with a fake tmux
// and a synthetic home. No test here runs the real tmux binary or reads the
// real home directory.
func importTestEnv(t *testing.T) (root string, run func(args ...string) (string, error), tmuxCalls *int) {
	wintest.NeedSourceTree(t) // reads the importer testdata of the repository
	t.Helper()
	root = t.TempDir()
	live, err := os.ReadFile(filepath.Join("..", "..", "internal", "importer", "testdata", "tmux-list-panes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	deps := importDeps{
		home: "/fixture-home",
		tmux: func(args []string) (string, error) {
			calls++
			if strings.Join(args, " ") != "list-panes -a -F "+importer.TmuxListPanesFormat {
				return "", errors.New("unexpected tmux args")
			}
			return string(live), nil
		},
	}
	run = func(args ...string) (string, error) {
		var out bytes.Buffer
		err := runImport(append([]string{"--dir", root}, args...), &out, deps)
		return out.String(), err
	}
	return root, run, &calls
}

func listFiles(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	_ = filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.Mode().IsRegular() {
			rel, _ := filepath.Rel(root, p)
			out = append(out, rel)
		}
		return nil
	})
	return out
}

func TestImportTmuxPreviewWritesNothing(t *testing.T) {
	wintest.NeedSourceTree(t) // reads repository files
	root, run, calls := importTestEnv(t)
	out, err := run("tmux")
	if err != nil {
		t.Fatal(err)
	}
	if *calls != 1 {
		t.Errorf("tmux list-panes called %d times, want 1", *calls)
	}
	for _, want := range []string{"preview", `tab 1 "api:editor"`, "start: tail -f notes.log | grep TODO", ".rysh/imports/tmux.rysh"} {
		if !strings.Contains(out, want) {
			t.Errorf("preview lacks %q:\n%s", want, out)
		}
	}
	if files := listFiles(t, root); len(files) != 0 {
		t.Errorf("preview wrote %q", files)
	}
}

func TestImportJSON(t *testing.T) {
	wintest.NeedSourceTree(t) // reads repository files
	_, run, _ := importTestEnv(t)
	out, err := run("tmux", "--json", "--session", "api")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Source string
		Tabs   []struct{ Name string }
		Writes []string
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("--json output is not JSON: %v\n%s", err, out)
	}
	if doc.Source != "tmux" || len(doc.Tabs) != 2 || doc.Writes[0] != ".rysh/imports/tmux-api.rysh" {
		t.Errorf("json = %+v", doc)
	}
}

func TestImportApplyAndUndo(t *testing.T) {
	root, run, _ := importTestEnv(t)
	cfgFile := filepath.Join(root, "zellij.kdl")
	if err := os.WriteFile(cfgFile, []byte(`layout { tab name="a" { pane command="htop"; }; }`), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := run("zellij", cfgFile, "--apply")
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, ".rysh", "imports", "zellij-zellij.rysh")
	data, err := os.ReadFile(script)
	if err != nil {
		t.Fatalf("apply did not write the script: %v\n%s", err, out)
	}
	if !strings.Contains(string(data), "htop") || !strings.Contains(out, "rysh script .rysh/imports/zellij-zellij.rysh") {
		t.Errorf("apply output/script:\n%s\n%s", out, data)
	}
	if _, err := run("--undo"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(script); !os.IsNotExist(err) {
		t.Error("undo must remove the script the import created")
	}
	if _, err := run("--undo"); err == nil {
		t.Error("undo with nothing to undo must fail")
	}
}

func TestImportUsageErrors(t *testing.T) {
	wintest.NeedSourceTree(t) // reads repository files
	_, run, calls := importTestEnv(t)
	for _, args := range [][]string{{}, {"nosuch"}, {"zellij"}, {"tmux", "a", "b"}, {"tmux", "--bogus"}} {
		if _, err := run(args...); err == nil {
			t.Errorf("rysh import %q: want an error", args)
		}
	}
	if *calls != 0 {
		t.Errorf("a usage error must not reach tmux (%d calls)", *calls)
	}
}

func TestImportTmuxFileDoesNotRunTmux(t *testing.T) {
	wintest.NeedSourceTree(t) // reads repository files
	root, run, calls := importTestEnv(t)
	src, err := os.ReadFile(filepath.Join("..", "..", "internal", "importer", "testdata", "tmuxp-shop.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(root, "shop.yaml")
	if err := os.WriteFile(f, src, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := run("tmux", f)
	if err != nil {
		t.Fatal(err)
	}
	if *calls != 0 {
		t.Error("importing a tmuxp file must not run tmux")
	}
	if !strings.Contains(out, `tab 1 "dev"`) {
		t.Errorf("preview:\n%s", out)
	}
}

func TestImportMCPApplyAndUndo(t *testing.T) {
	wintest.NeedSourceTree(t) // reads repository files
	root, run, _ := importTestEnv(t)
	src, err := os.ReadFile(filepath.Join("..", "..", "internal", "importer", "testdata", "mcp-project.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run("mcp"); err == nil || !strings.Contains(err.Error(), ".mcp.json") {
		t.Fatalf("no .mcp.json in the project must name the file it looked for, got %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".mcp.json"), src, 0o644); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(root, ".rysh", "mcp.json")
	if err := os.MkdirAll(filepath.Dir(store), 0o755); err != nil {
		t.Fatal(err)
	}
	orig := []byte("[\n  {\"name\": \"mine\", \"transport\": \"stdio\", \"command\": \"x\"}\n]\n")
	if err := os.WriteFile(store, orig, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := run("mcp")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "MCP servers: 4") {
		t.Errorf("preview:\n%s", shown(out))
	}
	if got, _ := os.ReadFile(store); string(got) != string(orig) {
		t.Fatal("preview changed .rysh/mcp.json")
	}
	if _, err := run("mcp", "--apply"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(store)
	if !strings.Contains(string(got), `"mine"`) || !strings.Contains(string(got), `"tracker"`) || strings.Contains(string(got), "placeholder-value") {
		t.Errorf("store after apply:\n%s", shown(got))
	}
	if _, err := run("--undo"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(store); string(got) != string(orig) {
		t.Errorf("undo did not restore .rysh/mcp.json exactly:\n%s", shown(got))
	}
}

func TestImportWarpAndITerm2(t *testing.T) {
	wintest.NeedSourceTree(t) // reads repository files
	root, run, calls := importTestEnv(t)
	td := filepath.Join("..", "..", "internal", "importer", "testdata")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"warp", filepath.Join(td, "warp-dev.yaml")}, `tab 2 "app"`},
		{[]string{"iterm2", filepath.Join(td, "iterm2-arrangement.plist")}, `tab 1 "editor"`},
		{[]string{"iterm2", filepath.Join(td, "iterm2-arrangement.plist"), "--arrangement", "Other"}, ".rysh/imports/iterm2-other.rysh"},
	} {
		out, err := run(c.args...)
		if err != nil {
			t.Fatalf("%q: %v", c.args, err)
		}
		if !strings.Contains(out, c.want) {
			t.Errorf("%q preview lacks %q:\n%s", c.args, c.want, out)
		}
	}
	if _, err := run("warp"); err == nil {
		t.Error("warp without a file must be an error")
	}
	if _, err := run("tmux", "--arrangement", "x"); err == nil {
		t.Error("--arrangement applies to iterm2 only")
	}
	if _, err := run("warp", filepath.Join(td, "warp-dev.yaml"), "--session", "x"); err == nil {
		t.Error("--session applies to live tmux only")
	}
	if *calls != 0 || len(listFiles(t, root)) != 0 {
		t.Error("a preview must not run tmux or write files")
	}
}

func TestImportClaudeApplyAndUndo(t *testing.T) {
	root, run, _ := importTestEnv(t)
	if _, err := run("claude"); err == nil || !strings.Contains(err.Error(), ".claude/settings.json") {
		t.Fatalf("no settings in the project must name the files it looked for, got %v", err)
	}
	td := filepath.Join("..", "..", "internal", "importer", "testdata")
	if err := os.MkdirAll(filepath.Join(root, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	for src, dst := range map[string]string{"claude-settings.json": "settings.json", "claude-settings-local.json": "settings.local.json"} {
		data, err := os.ReadFile(filepath.Join(td, src))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".claude", dst), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pol := filepath.Join(root, ".rysh", "policy.yaml")
	if err := os.MkdirAll(filepath.Dir(pol), 0o755); err != nil {
		t.Fatal(err)
	}
	orig := []byte("# mine\nbash:\n  deny: [rm]\n")
	if err := os.WriteFile(pol, orig, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := run("claude")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{".claude/settings.json", ".claude/settings.local.json", `"curl*"`, "REVIEW comments only"} {
		if !strings.Contains(out, want) {
			t.Errorf("preview lacks %q:\n%s", want, shown(out))
		}
	}
	if strings.Contains(out, "placeholder-value") {
		t.Error("a settings env value reached the preview")
	}
	if _, err := run("claude", "--apply"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(pol)
	if !strings.Contains(string(got), "# mine") || !strings.Contains(string(got), `"curl*"`) {
		t.Errorf("policy after apply:\n%s", shown(got))
	}
	if _, err := run("--undo"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(pol); string(got) != string(orig) {
		t.Errorf("undo did not restore policy.yaml exactly:\n%s", shown(got))
	}
}

// shown is test output fit for a failure message. Output that carries one of
// the fixtures' synthetic secret values is withheld rather than printed: a
// failure message ends up in committed RED logs.
func shown[T string | []byte](text T) string {
	if strings.Contains(string(text), "placeholder-value") {
		return "(output withheld: it contains a fixture secret value)"
	}
	return string(text)
}

// conductorTestEnv is a project dir (where the import writes) plus a repo
// with one legacy Conductor workspace, read through a fake git.
func conductorTestEnv(t *testing.T) (root, repo string, run func(args ...string) (string, error), gitCalls *[]string) {
	t.Helper()
	return conductorTestEnvHome(t, "/fixture-home")
}

// conductorTestEnvHome is conductorTestEnv with home as the home directory.
func conductorTestEnvHome(t *testing.T, home string) (root, repo string, run func(args ...string) (string, error), gitCalls *[]string) {
	t.Helper()
	root, repo = t.TempDir(), filepath.Join(t.TempDir(), "shop")
	ws := filepath.Join(repo, ".conductor", "lima")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "conductor.json"), []byte(`{"scripts":{"setup":"npm ci","run":"npm start"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	porcelain := "worktree " + repo + "\nHEAD 1111111111111111111111111111111111111111\nbranch refs/heads/main\n\n" +
		"worktree " + ws + "\nHEAD 2222222222222222222222222222222222222222\nbranch refs/heads/lima\n\n"
	var calls []string
	deps := importDeps{
		home: home,
		git: func(dir string, args []string) (string, error) {
			calls = append(calls, strings.Join(args, " "))
			switch strings.Join(args, " ") {
			case "rev-parse --path-format=absolute --git-common-dir":
				// Like git: the repository and anything below it (its
				// workspaces under .conductor/ included).
				if dir != repo && !strings.HasPrefix(dir, repo+string(filepath.Separator)) {
					return "", errors.New("not a git repository")
				}
				return filepath.Join(repo, ".git") + "\n", nil
			case "worktree list --porcelain":
				if dir != repo {
					return "", errors.New("worktree list must run in the main checkout, ran in " + dir)
				}
				return porcelain, nil
			}
			return "", errors.New("unexpected git args")
		},
	}
	run = func(args ...string) (string, error) {
		var out bytes.Buffer
		err := runImport(append([]string{"--dir", root}, args...), &out, deps)
		return out.String(), err
	}
	return root, repo, run, &calls
}

func TestImportConductor(t *testing.T) {
	root, repo, run, calls := conductorTestEnv(t)
	// Run from inside a workspace: the import finds the main checkout itself.
	out, err := run("conductor", filepath.Join(repo, ".conductor", "lima"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"rysh import conductor", `tab 1 "conductor shop"`, `pane 1 "lima"  cwd`, "npm start", `setup script "npm ci" was not run`, ".rysh/imports/conductor-shop.rysh"} {
		if !strings.Contains(out, want) {
			t.Errorf("preview lacks %q:\n%s", want, out)
		}
	}
	if files := listFiles(t, root); len(files) != 0 {
		t.Errorf("preview wrote %q", files)
	}
	for _, c := range *calls {
		if !strings.HasPrefix(c, "rev-parse ") && c != "worktree list --porcelain" {
			t.Errorf("the import ran git %q; it may only read", c)
		}
	}
	if _, err := run("conductor", repo, "--apply"); err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile(filepath.Join(root, ".rysh", "imports", "conductor-shop.rysh"))
	if err != nil || !strings.Contains(string(script), "npm start") {
		t.Errorf("applied script: %v\n%s", err, script)
	}
}

func TestImportConductorFlags(t *testing.T) {
	_, repo, run, _ := conductorTestEnv(t)
	if _, err := run("tmux", "--workspaces", "/x"); err == nil || !strings.Contains(err.Error(), "conductor and t3code only") {
		t.Errorf("--workspaces on tmux: %v", err)
	}
	if _, err := run("conductor", repo, "--workspaces", filepath.Join(repo, "elsewhere")); err == nil || !strings.Contains(err.Error(), "no Conductor workspaces") {
		t.Errorf("--workspaces with nothing there: %v", err)
	}
	if _, err := run("conductor", t.TempDir()); err == nil || !strings.Contains(err.Error(), "not a git repository") {
		t.Errorf("a non-repo dir: %v", err)
	}
}

// Conductor reads ~/.conductor/settings.toml and an organization's
// ~/.conductor/settings.managed.toml as well as the repository's files, and
// gives scripts CONDUCTOR_DEFAULT_BRANCH, origin's HEAD. All three are read
// from disk; git is not asked for any of them.
func TestImportConductorReadsUserAndManagedSettingsAndDefaultBranch(t *testing.T) {
	home := t.TempDir()
	_, repo, run, calls := conductorTestEnvHome(t, home)
	for rel, body := range map[string]string{
		filepath.Join(home, ".conductor", "settings.toml"):               "[scripts]\nsetup = \"make deps\"\n",
		filepath.Join(home, ".conductor", "settings.managed.toml"):       "[scripts]\nrun_mode = \"nonconcurrent\"\n",
		filepath.Join(repo, ".git", "refs", "remotes", "origin", "HEAD"): "ref: refs/remotes/origin/trunk\n",
	} {
		if err := os.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(rel, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := run("conductor", repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"$HOME/.conductor/settings.toml", "$HOME/.conductor/settings.managed.toml",
		"nonconcurrent", "CONDUCTOR_DEFAULT_BRANCH='trunk'",
		// conductor.json's setup wins over the user's: the user layer only
		// fills what the repository leaves out.
		`setup script "npm ci"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("preview lacks %q:\n%s", want, out)
		}
	}
	if len(*calls) != 2 {
		t.Errorf("git calls = %q, want the same two read-only ones", *calls)
	}
}

// S1 CI: --dry-run is an explicit preview — the same output, nothing written —
// and refusing it together with --apply.
func TestImportDryRun(t *testing.T) {
	root, repo, run, _ := conductorTestEnv(t)
	preview, err := run("conductor", repo)
	if err != nil {
		t.Fatal(err)
	}
	dry, err := run("conductor", repo, "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	if dry != preview {
		t.Errorf("--dry-run output differs from the preview:\n--- dry ---\n%s\n--- preview ---\n%s", dry, preview)
	}
	if files := listFiles(t, root); len(files) != 0 {
		t.Errorf("--dry-run wrote %q", files)
	}
	if _, err := run("conductor", repo, "--dry-run", "--apply"); err == nil || !strings.Contains(err.Error(), "--dry-run") {
		t.Errorf("--dry-run with --apply: %v", err)
	}
	if _, err := run("conductor", repo, "--dry-run", "--json"); err != nil {
		t.Errorf("--dry-run --json: %v", err)
	}
}

// From a subdirectory of the main checkout, the import finds the repository.
func TestImportConductorFromASubdirectory(t *testing.T) {
	_, repo, run, _ := conductorTestEnv(t)
	sub := filepath.Join(repo, "web", "src")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := run("conductor", sub)
	if err != nil || !strings.Contains(out, `tab 1 "conductor shop"`) {
		t.Errorf("from a subdirectory: %v\n%s", err, out)
	}
}

// T3-11: `rysh import t3code [repo-dir]` reads the repo-root t3.json through the same fake git as conductor.
func t3codeTestEnv(t *testing.T, root string) (repo, wts string, run func(args ...string) (string, error)) {
	t.Helper()
	repo, wts = filepath.Join(t.TempDir(), "shop"), filepath.Join(t.TempDir(), "t3wt")
	ws := filepath.Join(wts, "alpha")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	t3 := `{"defaultThreadEnvMode":"worktree","scripts":[{"name":"Setup","command":"npm ci","runOnWorktreeCreate":true},{"name":"Dev","command":"npm start"}]}`
	if err := os.WriteFile(filepath.Join(repo, "t3.json"), []byte(t3), 0o644); err != nil {
		t.Fatal(err)
	}
	if root == "" {
		root = repo
	}
	porcelain := "worktree " + repo + "\nHEAD 1111111111111111111111111111111111111111\nbranch refs/heads/main\n\n" +
		"worktree " + ws + "\nHEAD 2222222222222222222222222222222222222222\nbranch refs/heads/t3/alpha\n\n"
	deps := importDeps{
		home: "/fixture-home",
		git: func(dir string, args []string) (string, error) {
			switch strings.Join(args, " ") {
			case "rev-parse --path-format=absolute --git-common-dir":
				if dir != repo && !strings.HasPrefix(dir, repo+string(filepath.Separator)) {
					return "", errors.New("not a git repository")
				}
				return filepath.Join(repo, ".git") + "\n", nil
			case "worktree list --porcelain":
				return porcelain, nil
			}
			return "", errors.New("unexpected git args " + strings.Join(args, " "))
		},
	}
	run = func(args ...string) (string, error) {
		var out bytes.Buffer
		err := runImport(append([]string{"--dir", root}, args...), &out, deps)
		return out.String(), err
	}
	return repo, wts, run
}

func TestImportT3CodePreviewApplyUndo(t *testing.T) {
	repo, wts, run := t3codeTestEnv(t, "")
	out, err := run("t3code", repo, "--workspaces", wts)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"rysh import t3code", `tab 1 "t3code shop"`, `"alpha (t3/alpha)"`, "npm start", ".rysh/t3code-setup.sh", ".rysh/workspace.yaml", ".rysh/imports/t3code-shop.rysh"} {
		if !strings.Contains(out, want) {
			t.Errorf("preview lacks %q:\n%s", want, out)
		}
	}
	if files := listFiles(t, repo); strings.Join(files, ",") != "t3.json" {
		t.Errorf("preview wrote %q", files)
	}
	if _, err := run("t3code", repo, "--workspaces", wts, "--apply"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(repo, ".rysh", "t3code-setup.sh"))
	if err != nil || wintest.PermDiffers(t, fi.Mode(), 0o755) {
		t.Fatalf("setup script: %v %v", fi, err)
	}
	if data, _ := os.ReadFile(filepath.Join(repo, ".rysh", "workspace.yaml")); !strings.Contains(string(data), "setup: .rysh/t3code-setup.sh") {
		t.Errorf("workspace.yaml = %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(repo, ".rysh", "imports", "t3code-shop.rysh")); !strings.Contains(string(data), "npm start") {
		t.Errorf("layout script = %q", data)
	}
	if _, err := run("--undo"); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"t3code-setup.sh", "workspace.yaml", filepath.Join("imports", "t3code-shop.rysh")} {
		if _, err := os.Stat(filepath.Join(repo, ".rysh", rel)); !os.IsNotExist(err) {
			t.Errorf("undo left .rysh/%s: %v", rel, err)
		}
	}
}

func TestImportT3CodeOutsideTheRepoWritesNoSetup(t *testing.T) {
	root := t.TempDir()
	repo, wts, run := t3codeTestEnv(t, root)
	out, err := run("t3code", repo, "--workspaces", wts)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "t3code-setup.sh") && !strings.Contains(out, "inside the repository") {
		t.Errorf("outside the repo the setup must not be written:\n%s", out)
	}
	if _, err := run("t3code", repo, "--workspaces", wts, "--apply"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, ".rysh", "workspace.yaml")); !os.IsNotExist(err) {
		t.Errorf("workspace.yaml written in a dir that is not the repository: %v", err)
	}
}

func TestImportT3CodeErrorsAndFlags(t *testing.T) {
	repo, _, run := t3codeTestEnv(t, "")
	if err := os.Remove(filepath.Join(repo, "t3.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := run("t3code", repo); err == nil || !strings.Contains(err.Error(), "no t3.json") {
		t.Errorf("no t3.json: %v", err)
	}
	if _, err := run("tmux", "--workspaces", "/x"); err == nil || !strings.Contains(err.Error(), "t3code") {
		t.Errorf("--workspaces on tmux must name the sources that take it: %v", err)
	}
	if _, err := run("t3code", t.TempDir()); err == nil || !strings.Contains(err.Error(), "not a git repository") {
		t.Errorf("a non-repo dir: %v", err)
	}
}

// TS-1: under the `ry` build the preview's own words say ry, but a command is shown exactly as t3.json has it.
func TestImportT3CodePreviewShowsCommandsUnrewritten(t *testing.T) {
	orig := os.Args[0]
	os.Args[0] = "/usr/local/bin/ry"
	t.Cleanup(func() { os.Args[0] = orig })
	repo, wts, run := t3codeTestEnv(t, "")
	t3 := `{"scripts":[{"name":"Setup","command":"rysh script .rysh/boot.rysh","runOnWorktreeCreate":true},{"name":"Dev","command":"rysh serve"}]}`
	if err := os.WriteFile(filepath.Join(repo, "t3.json"), []byte(t3), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := run("t3code", repo, "--workspaces", wts)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ry import t3code", `"Setup": "rysh script .rysh/boot.rysh"`, "start: rysh serve"} {
		if !strings.Contains(out, want) {
			t.Errorf("preview lacks %q:\n%s", want, out)
		}
	}
}

// copyTree copies the importer testdata dir src into dst (IMPORT-PACK).
func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if fi.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestImportCursorDryRunWritesNothing(t *testing.T) {
	wintest.NeedSourceTree(t) // reads repository files
	root, run, calls := importTestEnv(t)
	copyTree(t, filepath.Join("..", "..", "internal", "importer", "testdata", "cursor"), root)
	before := listFiles(t, root)
	out, err := run("cursor")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"preview", "AGENTS.md", ".rysh/mcp.json", "TRACKER_TOKEN", "STRIPE_SECRET_KEY"} {
		if !strings.Contains(out, want) {
			t.Errorf("preview lacks %q:\n%s", want, shown(out))
		}
	}
	for _, never := range []string{"placeholder-value", "not-a-real-value-123"} {
		if strings.Contains(out, never) {
			t.Fatalf("preview shows a credential value")
		}
	}
	if after := listFiles(t, root); strings.Join(after, ",") != strings.Join(before, ",") {
		t.Errorf("preview wrote files: %q -> %q", before, after)
	}
	if *calls != 0 {
		t.Errorf("cursor import ran tmux %d times", *calls)
	}
	if _, err := run("cursor", "--apply"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "AGENTS.md")); !strings.Contains(string(b), importer.CursorBegin) {
		t.Errorf("apply did not write the section:\n%s", shown(b))
	}
	if _, err := run("--undo"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, "AGENTS.md")); !os.IsNotExist(err) {
		t.Error("undo must remove the AGENTS.md the import created")
	}
}

func TestImportVibeKanbanFileAndDatabase(t *testing.T) {
	wintest.NeedSourceTree(t) // reads repository files
	root := t.TempDir()
	rows, err := os.ReadFile(filepath.Join("..", "..", "internal", "importer", "testdata", "vibe-kanban-rows.json"))
	if err != nil {
		t.Fatal(err)
	}
	var gotDB, gotQuery string
	deps := importDeps{
		home: "/fixture-home",
		sqlite: func(db, query string) (string, error) {
			gotDB, gotQuery = db, query
			return string(rows), nil
		},
	}
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := runImport(append([]string{"--dir", root}, args...), &out, deps)
		return out.String(), err
	}

	// A file argument (an export) is read; no database is opened.
	file := filepath.Join(t.TempDir(), "rows.json")
	if err := os.WriteFile(file, rows, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := run("vibe-kanban", file, "--project", "shop")
	if err != nil {
		t.Fatal(err)
	}
	if gotDB != "" || !strings.Contains(out, ".rysh/imports/vibe-kanban-shop.rysh") || !strings.Contains(out, "Fix checkout total") {
		t.Errorf("db=%q preview:\n%s", gotDB, shown(out))
	}
	if files := listFiles(t, root); len(files) != 0 {
		t.Errorf("preview wrote %q", files)
	}

	// Without a file: the fixed read-only query against Vibe Kanban's db.sqlite.
	if _, err := run("vibe-kanban"); err != nil {
		t.Fatal(err)
	}
	if filepath.Base(gotDB) != "db.sqlite" || !strings.Contains(gotDB, "vibe-kanban") || gotQuery != importer.VibeKanbanQuery {
		t.Errorf("sqlite called with db=%q query=%q", gotDB, gotQuery)
	}
	if strings.Contains(gotDB, "credentials") {
		t.Error("the import must not read Vibe Kanban's credentials file")
	}
}
