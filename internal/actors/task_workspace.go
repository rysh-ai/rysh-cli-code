// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"

	"github.com/rysh-ai/rysh-cli-code/internal/multirepo"
	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
	"github.com/rysh-ai/rysh-cli-code/internal/taskboard"
	"github.com/rysh-ai/rysh-cli-code/internal/workspacecfg"
	"github.com/rysh-ai/rysh-cli-code/internal/worktree"
)

// SC-E2 E2-2 (out/surpass-e2-design.md decision 4, security-lead ledger 435): a started task is a workspace. Its
// pane opens in the first repo's worktree, born with task.id (and the sandbox stamp when the workspace names one).
// On the first start each repo's trusted .rysh/workspace.yaml copies the owner's env files into the worktree, and
// its setup script is typed into the pane: a tracked script equal to the trusted copy, as one quoted path, never
// run by the daemon itself.

// metaTaskID marks the pane a task's workspace opened.
const metaTaskID = "task.id"

type taskWorkspaceIn struct {
	Task        taskboard.Task
	SessionRoot string // the session's own repository: the only one workspace trust covers
	Trusted     bool   // the session's workspace is trusted now (WT-3)
	First       bool   // this start created the worktrees: copy and set up
	Sandbox     string // --sandbox, typed by the user
	Settings    sandbox.Settings
	SettingsErr error
	RyshDir     string
}

type taskWorkspace struct {
	Repos []taskboard.TaskRepo // the task's repos, with Copied filled on the first start
	Lines []string
	Cwd   string
	Meta  map[string]string
	Setup string // the line typed into the pane, or ""
}

func sameDir(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && ra == rb
}

func prepareTaskWorkspace(in taskWorkspaceIn) (taskWorkspace, error) {
	t := in.Task
	ws := taskWorkspace{Repos: append([]taskboard.TaskRepo(nil), t.Repos...), Meta: map[string]string{metaTaskID: t.ID}}
	if len(ws.Repos) == 0 || ws.Repos[0].Worktree == "" {
		return ws, fmt.Errorf("task %s is not started", t.ID)
	}
	ws.Cwd = ws.Repos[0].Worktree
	var setups []string
	sbx, sbxTrusted := "", false
	for i := range ws.Repos {
		r := &ws.Repos[i]
		name := filepath.Base(r.Root)
		trusted := in.Trusted && sameDir(r.Root, in.SessionRoot)
		cfg, notes, err := workspacecfg.Load(r.Root, trusted)
		if err != nil {
			ws.Lines = append(ws.Lines, fmt.Sprintf("%s: %v (nothing copied or run)", name, err))
			continue
		}
		if !trusted && in.Trusted && (cfg.Sandbox != "" || hasWorkspaceFile(r.Root)) && !sameDir(r.Root, in.SessionRoot) {
			ws.Lines = append(ws.Lines, fmt.Sprintf("%s: %s is outside this session's trusted workspace: setup, archive and copy skipped", name, workspacecfg.File))
		}
		for _, n := range notes {
			ws.Lines = append(ws.Lines, name+": "+n)
		}
		if cfg.Sandbox != "" && sbx == "" {
			sbx, sbxTrusted = cfg.Sandbox, trusted
		}
		if !in.First {
			continue
		}
		copied, refused := workspacecfg.CopyEnv(r.Root, r.Worktree, cfg.Copy)
		for _, c := range copied {
			r.Copied = append(r.Copied, c.Path)
			ws.Lines = append(ws.Lines, fmt.Sprintf("%s: copied %s (%d bytes)", name, c.Path, c.Bytes))
		}
		for _, f := range refused {
			ws.Lines = append(ws.Lines, fmt.Sprintf("%s: not copied: %s", name, f.Reason))
		}
		if cfg.Setup != "" {
			if err := sameTrustedScript(r.Root, r.Worktree, cfg.Setup); err != nil {
				ws.Lines = append(ws.Lines, fmt.Sprintf("%s: setup not run: %v", name, err))
				continue
			}
			setups = append(setups, taskScriptLine(t.ID, *r, cfg.Setup))
		}
	}
	ws.Setup = strings.Join(setups, " && ")

	profile, err := taskSandbox(in, sbx, sbxTrusted, &ws.Lines)
	if err != nil {
		return ws, err
	}
	if profile != "" {
		ws.Meta[metaAgentSandbox] = profile
		ws.Meta[metaAgentSandboxDir] = in.RyshDir
	}
	return ws, nil
}

// taskScriptLine runs a checked script in the repo's worktree with the task's variables: one quoted path, the
// trusted copy in the main checkout (cli-core review F2).
func taskScriptLine(id string, r taskboard.TaskRepo, script string) string {
	return "cd " + shellQuoteAnyShell(r.Worktree) +
		" && RYSH_TASK_ID=" + shellQuoteAnyShell(id) +
		" RYSH_ROOT_PATH=" + shellQuoteAnyShell(r.Root) +
		" RYSH_WORKSPACE_PATH=" + shellQuoteAnyShell(r.Worktree) +
		" " + shellQuoteAnyShell(workspacecfg.ScriptPath(r.Root, script))
}

func hasWorkspaceFile(root string) bool {
	_, err := os.Lstat(filepath.Join(root, filepath.FromSlash(workspacecfg.File)))
	return err == nil
}

// sameTrustedScript checks the worktree's script is tracked and byte-equal to the main checkout's, which is the copy
// workspace trust hashed (E2-1): a task branch cannot swap in a script nobody trusted.
func sameTrustedScript(root, wt, rel string) error {
	for _, dir := range []string{root, wt} {
		if err := workspacecfg.CheckScript(dir, rel); err != nil {
			return err
		}
	}
	a, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(wt, filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	if !bytes.Equal(a, b) {
		return fmt.Errorf("%s in the worktree differs from the trusted copy in the main checkout", rel)
	}
	return nil
}

// taskSandbox decides the profile the task's pane is stamped with. A typed --sandbox may not replace the one
// workspace.yaml names. An untrusted file's profile applies only when it is at least as strict as the session's
// own (E2-5): with no session default or requirement any sandbox is stricter than none; otherwise only the
// session's own default is known to be as strict, so another name is ignored with a line.
func taskSandbox(in taskWorkspaceIn, fromFile string, fileTrusted bool, lines *[]string) (string, error) {
	if in.Sandbox != "" && fromFile != "" && in.Sandbox != fromFile {
		return "", fmt.Errorf("task %s: %s names sandbox %s; --sandbox %s may not replace it", in.Task.ID, workspacecfg.File, fromFile, in.Sandbox)
	}
	profile := in.Sandbox
	if profile == "" && fromFile != "" {
		if !fileTrusted && (in.Settings.Default != "" || in.Settings.Required) && fromFile != in.Settings.Default {
			*lines = append(*lines, fmt.Sprintf("%s is not trusted: its sandbox %s ignored (the session's own sandbox settings apply)", workspacecfg.File, fromFile))
			return "", nil
		}
		profile = fromFile
	}
	if profile == "" {
		return "", nil
	}
	if in.SettingsErr != nil {
		return "", fmt.Errorf("cannot read this workspace's sandbox settings, so the task's pane does not open: %v", in.SettingsErr)
	}
	if _, err := sandbox.Resolve(in.RyshDir, profile); err != nil {
		return "", fmt.Errorf("task %s: sandbox %s: %v", in.Task.ID, profile, err)
	}
	return profile, nil
}

// taskPane is the open pane of task id's workspace, or "".
func (w *WorkspaceActor) taskPane(id string) string {
	for _, info := range w.tabs {
		tabSnap := w.queryTabSnapshot(info.id)
		if tabSnap == nil {
			continue
		}
		for p := range domain.PanesInTab(tabSnap) {
			if p.Meta[metaTaskID] == id {
				return p.ID
			}
		}
	}
	return ""
}

// openTaskPane opens the task's pane group in the caller's lane, born in ws.Cwd with ws.Meta, and types the setup
// line once the pane exists. The pane is not a design-008 worktree user: the task's worktrees outlive their pane
// and go only with `##task archive`.
func (w *WorkspaceActor) openTaskPane(o ryshOut, srcPane string, t taskboard.Task, ws taskWorkspace) {
	if id := w.taskPane(t.ID); id != "" {
		o.Row("  workspace pane already open (%.8s)", id)
		return
	}
	if err := w.checkLimits(1); err != nil {
		o.Row("  no pane opened: %v", err)
		return
	}
	tab := w.resolveOriginTab(srcPane)
	if tab == nil {
		o.Row("  no pane opened: no active tab")
		return
	}
	laneID := w.resolveLaneInTab(tab, "")
	if laneID == "" {
		o.Row("  no pane opened: no active lane")
		return
	}
	paneID := uuid.NewString()
	_ = w.pub.Send(msg.T("tab", tab.id, "inbox"), &msg.MsgTabCreatePaneGroupInLane{
		LaneID: laneID, Title: "task " + t.ID, GroupID: uuid.NewString(), WorkingDir: ws.Cwd, PaneID: paneID, Meta: ws.Meta,
	})
	w.resCounts.panes++
	w.restoreFocusAfterCreate(srcPane)
	w.persistToKV()
	o.Row("  workspace pane %.8s opened in %s", paneID, ws.Cwd)
	if p := ws.Meta[metaAgentSandbox]; p != "" {
		o.Row("  agents in it run in sandbox %s", p)
	}
	if ws.Setup != "" {
		o.Row("  setup typed into the pane")
		w.scheduleTaskSetup(msg.MsgTaskSetupInPane{PaneID: paneID, Command: ws.Setup, Retries: claudeLaunchRetries})
	}
}

func (w *WorkspaceActor) scheduleTaskSetup(m msg.MsgTaskSetupInPane) {
	time.AfterFunc(claudeLaunchRetryEvery, func() {
		_ = w.pub.Send(msg.T("ws", "inbox"), &m)
	})
}

// handleTaskSetupInPane runs on the workspace mailbox: once the task's pane exists, type the setup line into it.
func (w *WorkspaceActor) handleTaskSetupInPane(m *msg.MsgTaskSetupInPane) {
	if w.paneSnapshotByID(m.PaneID) == nil {
		if m.Retries > 0 {
			next := *m
			next.Retries--
			w.scheduleTaskSetup(next)
		}
		return
	}
	_ = w.pub.Send(msg.T("pane", m.PaneID, "inbox"), &msg.MsgPaneExecShell{Command: m.Command})
}

// archiveScriptAction decides whether `##task archive` types the archive script (E2-6): only the holder's archive,
// only into the workspace's open pane, and never with --no-script. why says what was not run, or "".
func archiveScriptAction(holder, paneOpen, noScript bool, script string) (typed bool, why string) {
	switch {
	case script == "":
		return false, ""
	case noScript:
		return false, "archive script not run (--no-script)"
	case !holder:
		return false, "archive script not run: only the holder's archive runs the script"
	case !paneOpen:
		return false, "archive script not run: the workspace pane is not open"
	}
	return true, ""
}

// taskTrustedScript is the archive (or setup) script of repo r when its workspace.yaml is trusted and the worktree's
// copy equals the trusted one, else "" and why not.
func (w *WorkspaceActor) taskTrustedScript(r taskboard.TaskRepo, pick func(workspacecfg.Config) string) (string, string) {
	trusted := !w.workspaceUntrustedNow() && sameDir(r.Root, filepath.Dir(w.cfg.RyshDir))
	cfg, _, err := workspacecfg.Load(r.Root, trusted)
	if err != nil || pick(cfg) == "" {
		return "", ""
	}
	if err := sameTrustedScript(r.Root, r.Worktree, pick(cfg)); err != nil {
		return "", fmt.Sprintf("%s: archive script not run: %v", filepath.Base(r.Root), err)
	}
	return pick(cfg), ""
}

// handleTaskArchive implements `##task archive <id> [--no-script]` (SC-E2 decision 6). Every worktree must be
// clean first (design 008: agent work is never discarded); the holder's open pane gets the archive script and the
// archive finishes on a second `--no-script` call; then the pane closes, the copied env files go, each worktree is
// removed and its task/<id> branch kept.
func (w *WorkspaceActor) handleTaskArchive(o ryshOut, s *taskboard.Store, me, id string, noScript bool) error {
	t, _, err := s.Get(id)
	if err != nil {
		return err
	}
	holder := t.State == taskboard.StateClaimed && t.ClaimedBy == me
	if !holder && t.State != taskboard.StateDone {
		return fmt.Errorf("task %s: only its claimant can archive it (anyone can once it is done)", id)
	}
	if !t.ArchivedAt.IsZero() {
		return fmt.Errorf("task %s is already archived", id)
	}
	for _, r := range t.Repos {
		if r.Worktree == "" {
			continue
		}
		clean, err := worktree.IsClean(r.Worktree)
		if err != nil {
			return fmt.Errorf("task %s: %s: %v", id, r.Worktree, err)
		}
		if !clean {
			stat, _ := worktree.DiffStat(r.Worktree)
			return fmt.Errorf("task %s: worktree %s is not clean, kept (commit, review or discard first):\n%s", id, r.Worktree, stat)
		}
	}
	paneID := w.taskPane(id)
	for _, r := range t.Repos {
		if r.Worktree == "" {
			continue
		}
		script, bad := w.taskTrustedScript(r, func(c workspacecfg.Config) string { return c.Archive })
		if bad != "" {
			o.Row("  %s", bad)
		}
		typed, why := archiveScriptAction(holder, paneID != "", noScript, script)
		if why != "" {
			o.Row("  %s: %s", filepath.Base(r.Root), why)
		}
		if typed {
			_ = w.pub.Send(msg.T("pane", paneID, "inbox"), &msg.MsgPaneExecShell{Command: taskScriptLine(id, r, script)})
			o.Row("  archive script typed into the workspace pane; when it has finished: ##task archive %s --no-script", id)
			return nil
		}
	}
	if paneID != "" {
		if resp := w.handleCLIDeletePaneGroup(&msg.MsgCLIDeletePaneGroup{PaneGroupID: w.findPaneGroupID(paneID)}); !resp.OK {
			o.Row("  workspace pane not closed: %s", resp.Error)
		}
	}
	repos := append([]taskboard.TaskRepo(nil), t.Repos...)
	for i := range repos {
		r := &repos[i]
		if r.Worktree == "" {
			continue
		}
		for _, f := range workspacecfg.RemoveCopied(r.Worktree, r.Copied) {
			o.Row("  %s: copied file kept: %s", filepath.Base(r.Root), f.Reason)
		}
		if err := worktree.Remove(r.Root, r.Worktree, false); err != nil {
			return fmt.Errorf("task %s: %s: %v (the worktree is kept)", id, r.Worktree, err)
		}
		_ = worktree.Prune(r.Root)
		o.Row("  %s: worktree %s removed, branch %s kept", filepath.Base(r.Root), r.Worktree, r.Branch)
		r.Worktree, r.Copied = "", nil
	}
	if _, err := s.Archive(id, me, repos); err != nil {
		return err
	}
	o.Row("  archived; ##task restore %s brings it back", id)
	return nil
}

// handleTaskRestore implements `##task restore <id> [--setup] [--no-pane]`: each worktree comes back from its
// task/<id> branch, the env list is copied again, and the pane reopens; the setup script runs only with --setup.
func (w *WorkspaceActor) handleTaskRestore(o ryshOut, s *taskboard.Store, srcPane, me, id string, setup, noPane bool) error {
	t, _, err := s.Get(id)
	if err != nil {
		return err
	}
	if !(t.State == taskboard.StateClaimed && t.ClaimedBy == me) && t.State != taskboard.StateDone {
		return fmt.Errorf("task %s: only its claimant can restore it (anyone can once it is done)", id)
	}
	if t.ArchivedAt.IsZero() {
		return fmt.Errorf("task %s is not archived", id)
	}
	repos := append([]taskboard.TaskRepo(nil), t.Repos...)
	var made []int
	for i := range repos {
		r := &repos[i]
		if r.Branch == "" || r.Worktree != "" {
			continue
		}
		path := worktree.Dir(r.Root, r.Branch)
		err := error(nil)
		if _, statErr := os.Lstat(path); statErr == nil {
			err = fmt.Errorf("%s already exists", path)
		} else if !worktree.BranchExists(r.Root, r.Branch) {
			err = fmt.Errorf("its branch %s is gone", r.Branch)
		} else {
			err = worktree.Add(r.Root, path, r.Branch)
		}
		if err != nil {
			for _, j := range made {
				_ = worktree.Remove(repos[j].Root, repos[j].Worktree, false)
			}
			return fmt.Errorf("task %s: %s: %v (nothing restored)", id, filepath.Base(r.Root), err)
		}
		r.Worktree = path
		made = append(made, i)
	}
	set, setErr := sandbox.LoadSettings(w.cfg.RyshDir)
	restored := t
	restored.Repos = repos
	ws, prepErr := prepareTaskWorkspace(taskWorkspaceIn{
		Task: restored, SessionRoot: filepath.Dir(w.cfg.RyshDir), Trusted: !w.workspaceUntrustedNow(),
		First: true, Settings: set, SettingsErr: setErr, RyshDir: w.cfg.RyshDir,
	})
	if !setup {
		ws.Setup = ""
	}
	if t, err = s.Restore(id, me, ws.Repos); err != nil {
		return err
	}
	o.Row("%s", taskLine(t))
	for _, r := range t.Repos {
		o.Row("  %s  %s on %s", multirepo.Name(r), r.Worktree, r.Branch)
	}
	for _, l := range ws.Lines {
		o.Row("  %s", l)
	}
	if prepErr != nil {
		return prepErr
	}
	if !noPane {
		w.openTaskPane(o, srcPane, t, ws)
	}
	return nil
}

// taskListEntry is a task as `##task list --json` shows it: the stored task plus its board column.
type taskListEntry struct {
	taskboard.Task
	Status string `json:"status"`
}

func (w *WorkspaceActor) taskInReview(id string) bool {
	if w.review == nil {
		return false
	}
	_, ok := w.review.taskState(id)
	return ok
}

// windowTaskActor is the app window on the task board. The door's message carries no actor (cli-core review F1):
// only the web server's owner-door clients send it, and they are always the window.
const windowTaskActor = "user:owner"

// taskWorkspaceCommand runs the app window's new, start, archive or restore (MsgTaskWorkspaceCommand) as the window,
// opening a pane beside the focused one. Other verbs do not come this way.
func (w *WorkspaceActor) taskWorkspaceCommand(m *msg.MsgTaskWorkspaceCommand) *msg.MsgTaskWorkspaceReply {
	id := m.ID
	if m.Verb == "new" {
		var err error
		if id, err = w.newWindowTask(m.Title); err != nil {
			return &msg.MsgTaskWorkspaceReply{Error: err.Error()}
		}
	}
	args := []string{m.Verb, id}
	switch m.Verb {
	case "new":
		args[0] = "start"
		if m.Sandbox != "" {
			args = append(args, "--sandbox", m.Sandbox)
		}
	case "start":
		if m.Sandbox != "" {
			args = append(args, "--sandbox", m.Sandbox)
		}
	case "archive":
		if m.NoScript {
			args = append(args, "--no-script")
		}
	case "restore":
		if m.Setup {
			args = append(args, "--setup")
		}
	default:
		return &msg.MsgTaskWorkspaceReply{Error: "this door takes new, start, archive or restore"}
	}
	if m.NoPane && m.Verb != "archive" {
		args = append(args, "--no-pane")
	}
	var out strings.Builder
	err := w.handleTaskCommandAs(&out, w.activePaneID, windowTaskActor, args)
	r := &msg.MsgTaskWorkspaceReply{}
	for _, l := range strings.Split(out.String(), "\n") {
		if strings.TrimSpace(l) != "" {
			r.Lines = append(r.Lines, strings.TrimRight(l, " "))
		}
	}
	if err != nil {
		r.Error = err.Error()
	}
	return r
}

// newWindowTask adds a task over the session's own repository for the window and claims it (the New workspace
// button); the caller then starts it.
func (w *WorkspaceActor) newWindowTask(title string) (string, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return "", fmt.Errorf("a new workspace needs a title")
	}
	s, err := w.taskStore()
	if err != nil {
		return "", err
	}
	repos, err := multirepo.Resolve([]string{filepath.Dir(w.cfg.RyshDir)})
	if err != nil {
		return "", err
	}
	t, err := s.AddWithRepos(title, "", windowTaskActor, repos)
	if err != nil {
		return "", err
	}
	if _, err := s.Claim(t.ID, windowTaskActor); err != nil {
		return "", err
	}
	return t.ID, nil
}
