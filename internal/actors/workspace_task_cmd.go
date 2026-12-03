// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/multirepo"
	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
	"github.com/rysh-ai/rysh-cli-code/internal/taskboard"
)

// ##task (row TB; API root out/cli-core-tb-api.md): the session's task board.
// The claim is atomic in the store (internal/taskboard); this command names
// the caller (pane:<id>) and resolves @mentions to panes (given-name, title or
// id) or, failing that, to people (user:<name>). Mentioned and offered panes
// get a line in that pane.

const taskUsage = "##task add <title> [--repo <path>…] [-- <body>] | start <id> [--sandbox <profile>] [--no-pane] | archive <id> [--no-script] | restore <id> [--setup] [--no-pane] | list [--mine|--open] [--json] | show <id> [--json] | claim <id> | release <id> | handoff <id> @<who> [note] | withdraw <id> | done <id>"

func (w *WorkspaceActor) taskStore() (*taskboard.Store, error) {
	if w.nc == nil {
		return nil, errors.New("the task board needs the session's message bus")
	}
	js, err := w.nc.JetStream()
	if err != nil {
		return nil, err
	}
	return taskboard.Open(js, w.sessionName)
}

// taskActor resolves an @name: a pane if one matches, else a person.
func (w *WorkspaceActor) taskActor(name string) string {
	name = strings.TrimPrefix(strings.TrimSpace(name), "@")
	if id := w.resolvePaneID(name); id != "" {
		return "pane:" + id
	}
	return "user:" + name
}

// taskNotify tells a pane actor about a task; people see it on the board.
func (w *WorkspaceActor) taskNotify(actor, line string) {
	if id, ok := strings.CutPrefix(actor, "pane:"); ok && w.pub != nil {
		_ = w.pub.SendPaneRyshOutput(id, "\n[task] "+line+"\n")
	}
}

func taskLine(t taskboard.Task) string {
	who := ""
	switch t.State {
	case taskboard.StateClaimed:
		who = " by " + t.ClaimedBy
	case taskboard.StateOffered:
		who = " to " + t.OfferedTo
	}
	return fmt.Sprintf("%s  %-8s %s%s", t.ID, t.State, t.Title, who)
}

func (w *WorkspaceActor) handleTaskCommand(out *strings.Builder, srcPane string, args []string) error {
	return w.handleTaskCommandAs(out, srcPane, "pane:"+srcPane, args)
}

// handleTaskCommandAs is ##task run as actor me; srcPane is where a new workspace pane opens beside.
func (w *WorkspaceActor) handleTaskCommandAs(out *strings.Builder, srcPane, me string, args []string) error {
	o := ryshWriter(out)
	if len(args) == 0 {
		o.Usage(taskUsage)
		return errors.New("usage: " + taskUsage)
	}
	s, err := w.taskStore()
	if err != nil {
		return err
	}
	need := func(n int) error {
		if len(args) < n {
			o.Usage(taskUsage)
			return errors.New("usage: " + taskUsage)
		}
		return nil
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "add":
		words, roots := taskRepoFlags(rest)
		title, body, _ := strings.Cut(strings.Join(words, " "), " -- ")
		var repos []taskboard.TaskRepo
		if len(roots) > 0 {
			if repos, err = multirepo.Resolve(roots); err != nil {
				return err
			}
		}
		t, err := s.AddWithRepos(title, body, me, repos)
		if err != nil {
			return err
		}
		o.Row("added %s", taskLine(t))
		for _, r := range t.Repos {
			o.Row("  repo %s  %s", multirepo.Name(r), r.Root)
		}
		for _, m := range t.Mentions {
			w.taskNotify(w.taskActor(m), fmt.Sprintf("you were mentioned in %s: %s", t.ID, t.Title))
		}
	case "list":
		list, err := s.List()
		if err != nil {
			return err
		}
		var keep []taskboard.Task
		for _, t := range list {
			if hasFlag(rest, "--mine") && t.ClaimedBy != me && t.OfferedTo != me {
				continue
			}
			if hasFlag(rest, "--open") && t.State != taskboard.StateOpen && !(t.State == taskboard.StateOffered && t.OfferedTo == me) {
				continue
			}
			keep = append(keep, t)
		}
		if hasFlag(rest, "--json") {
			entries := make([]taskListEntry, 0, len(keep))
			for _, t := range keep {
				entries = append(entries, taskListEntry{Task: t, Status: taskboard.Status(t, w.taskInReview(t.ID))})
			}
			b, _ := json.Marshal(entries)
			out.Write(append(b, '\n'))
			return nil
		}
		o.Header(fmt.Sprintf("tasks (%d)", len(keep)))
		for _, t := range keep {
			o.Row("%s", taskLine(t))
		}
	case "show":
		if err := need(2); err != nil {
			return err
		}
		t, _, err := s.Get(rest[0])
		if err != nil {
			return err
		}
		if hasFlag(rest, "--json") {
			b, _ := json.Marshal(t)
			out.Write(append(b, '\n'))
			return nil
		}
		o.Row("%s", taskLine(t))
		if t.Body != "" {
			o.Row("  %s", t.Body)
		}
		for _, e := range t.History {
			o.Row("  %s %s %s %s", e.At.Format("15:04:05"), e.By, e.Op, e.To)
		}
	case "start":
		// G8: one worktree per repo on task/<id>, the claimant's only. SC-E2: then the task's workspace pane.
		if err := need(2); err != nil {
			return err
		}
		opts, sbx := taskStartFlags(rest[1:])
		t, _, err := s.Get(rest[0])
		if err != nil {
			return err
		}
		if len(t.Repos) == 0 {
			return fmt.Errorf("task %s names no repos (add it with --repo)", t.ID)
		}
		if t.State != taskboard.StateClaimed || t.ClaimedBy != me {
			return fmt.Errorf("task %s: only its claimant can start it (##task claim %s)", t.ID, t.ID)
		}
		ctx, cancel := context.WithTimeout(context.Background(), reviewTimeout)
		defer cancel()
		repos, err := multirepo.Start(ctx, t.ID, t.Repos)
		if err != nil {
			return err
		}
		changed := false
		for i := range repos {
			a, b := repos[i], t.Repos[i]
			if a.Base != b.Base || a.Branch != b.Branch || a.Worktree != b.Worktree {
				changed = true
			}
			repos[i].Copied = b.Copied
		}
		set, setErr := sandbox.LoadSettings(w.cfg.RyshDir)
		started := t
		started.Repos = repos
		ws, prepErr := prepareTaskWorkspace(taskWorkspaceIn{
			Task: started, SessionRoot: filepath.Dir(w.cfg.RyshDir), Trusted: !w.workspaceUntrustedNow(),
			First: changed, Sandbox: sbx, Settings: set, SettingsErr: setErr, RyshDir: w.cfg.RyshDir,
		})
		if changed {
			if t, err = s.SetRepos(t.ID, me, ws.Repos); err != nil {
				return err
			}
		}
		o.Row("%s", taskLine(t))
		for _, r := range t.Repos {
			o.Row("  %s  %s on %s (base %s)", multirepo.Name(r), r.Worktree, r.Branch, r.Base)
		}
		if !changed {
			o.Row("  already started")
		}
		for _, l := range ws.Lines {
			o.Row("  %s", l)
		}
		if prepErr != nil {
			return prepErr
		}
		if !opts["--no-pane"] {
			w.openTaskPane(o, srcPane, t, ws)
		}
	case "archive":
		if err := need(2); err != nil {
			return err
		}
		return w.handleTaskArchive(o, s, me, rest[0], hasFlag(rest[1:], "--no-script"))
	case "restore":
		if err := need(2); err != nil {
			return err
		}
		return w.handleTaskRestore(o, s, srcPane, me, rest[0], hasFlag(rest[1:], "--setup"), hasFlag(rest[1:], "--no-pane"))
	case "withdraw":
		if err := need(2); err != nil {
			return err
		}
		t, err := s.Withdraw(rest[0], me)
		if err != nil {
			return err
		}
		o.Row("%s", taskLine(t))
	case "claim", "release", "done":
		if err := need(2); err != nil {
			return err
		}
		var t taskboard.Task
		switch sub {
		case "claim":
			t, err = s.Claim(rest[0], me)
			if errors.Is(err, taskboard.ErrAlreadyYours) {
				o.Row("%s (already yours)", taskLine(t))
				return nil
			}
		case "release":
			t, err = s.Release(rest[0], me)
		case "done":
			t, err = s.Done(rest[0], me)
		}
		if err != nil {
			return err
		}
		o.Row("%s", taskLine(t))
	case "handoff":
		if err := need(3); err != nil {
			return err
		}
		to := w.taskActor(rest[1])
		t, err := s.Offer(rest[0], me, to)
		if err != nil {
			return err
		}
		note := strings.Join(rest[2:], " ")
		o.Row("%s", taskLine(t))
		w.taskNotify(to, fmt.Sprintf("%s handed you %s: %s%s (claim it: ##task claim %s)", me, t.ID, t.Title, prefixIf(" — ", note), t.ID))
	default:
		o.Usage(taskUsage)
		return fmt.Errorf("unknown ##task subcommand %q", sub)
	}
	return nil
}

// taskStartFlags reads `##task start <id>`'s flags: --no-pane, --sandbox <profile>.
func taskStartFlags(args []string) (flags map[string]bool, sandboxProfile string) {
	flags = map[string]bool{}
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--sandbox" && i+1 < len(args):
			sandboxProfile = args[i+1]
			i++
		default:
			flags[args[i]] = true
		}
	}
	return flags, sandboxProfile
}

// taskRepoFlags takes every "--repo <path>" out of args.
func taskRepoFlags(args []string) (rest, repos []string) {
	for i := 0; i < len(args); i++ {
		if args[i] == "--repo" && i+1 < len(args) {
			repos = append(repos, args[i+1])
			i++
			continue
		}
		rest = append(rest, args[i])
	}
	return rest, repos
}

func hasFlag(args []string, f string) bool {
	for _, a := range args {
		if a == f {
			return true
		}
	}
	return false
}

func prefixIf(p, s string) string {
	if s == "" {
		return ""
	}
	return p + s
}
