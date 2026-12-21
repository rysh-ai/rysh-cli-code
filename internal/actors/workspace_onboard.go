// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/rysh-ai/rysh-cli-code/internal/activation"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/onboardtpl"
	"github.com/rysh-ai/rysh-cli-code/internal/worktree"
)

// ONBOARD-2 (sprint 0.2.30 row E): a pane an onboarding template opened sends
// the template's activation word when its agent starts (noteAgentStarted), so
// the word rides every A1 rule (a1-cli-contract amendment 2026-12-05, C3).

// markTemplatePane notes that paneID was opened by onboarding template name,
// so the template's activation word goes when the agent in it starts. Only the
// fixed names are taken (C2).
func (w *WorkspaceActor) markTemplatePane(paneID, name string) error {
	if _, err := activation.TemplateWord(name); err != nil {
		return err
	}
	if w.templatePanes == nil {
		w.templatePanes = map[string]string{}
	}
	w.templatePanes[paneID] = name
	return nil
}

// handleOnboardCommand runs `##onboard templates` (the fixed list) and
// `##onboard template <name>` (open what the template asks for). Every refusal
// comes before a pane, a worktree or a prompt file exists.
func (w *WorkspaceActor) handleOnboardCommand(out *strings.Builder, paneID string, args []string) error {
	const usage = "usage: ##onboard templates | ##onboard template <" + "review-my-pr|fix-a-bug|nightly-report>"
	if len(args) == 1 && args[0] == "templates" {
		for _, t := range onboardtpl.All() {
			fmt.Fprintf(out, "  %-15s %s\n", t.Name, t.Title)
		}
		return nil
	}
	if len(args) != 2 || args[0] != "template" {
		return errors.New(usage)
	}
	t, err := onboardtpl.Get(args[1])
	if err != nil {
		return fmt.Errorf("%v (%s)", err, usage)
	}
	if why := claudeHooksRefusal(nativeAgentClaude); why != "" {
		return fmt.Errorf("##onboard: %s; nothing was started", why)
	}
	return onboardtpl.Open(context.Background(), &onboardOpener{w: w, out: out, src: paneID, name: t.Name}, t)
}

// onboardLaunch is the claude launch for a template pane: native, so the
// design-029 stamp runs and with it noteAgentStarted (C3), and carrying the
// template name to the point where the pane id exists.
func onboardLaunch(alias, sessionID, promptFile, cwd, template string) msg.MsgLaunchClaudeInPane {
	return msg.MsgLaunchClaudeInPane{
		Alias: alias, SessionID: sessionID, PromptFile: promptFile, Retries: claudeLaunchRetries,
		Cwd: cwd, Native: true, Template: template,
	}
}

// onboardOpener opens a template's panes the way `##pane new --worktree` and
// `##pane new --claude` do, and its schedule as a ##cron line into the pane.
type onboardOpener struct {
	w      *WorkspaceActor
	out    *strings.Builder
	src    string
	name   string
	alias  string // set by NewWorktree for the next pane, then by StartPane
	branch string
}

func (o *onboardOpener) NewWorktree(_ context.Context, _ string) (string, error) {
	base := o.w.baseDir()
	if !worktree.IsGitRepo(base) {
		return "", fmt.Errorf("%s is not a git repository", base)
	}
	root, err := worktree.RepoRoot(base)
	if err != nil {
		return "", err
	}
	if err := o.w.checkLimits(1); err != nil {
		return "", err
	}
	o.alias = o.w.generateUniqueAlias()
	branch, path := o.w.provisionPaneWorktree(o.out, root, "", o.alias)
	if branch == "" {
		return "", errors.New("the worktree was not created")
	}
	o.branch = branch
	return path, nil
}

func (o *onboardOpener) StartPane(_ context.Context, agent, prompt, dir string) error {
	if agent != nativeAgentClaude {
		return fmt.Errorf("agent %q is not supported here", agent)
	}
	w := o.w
	if err := w.checkLimits(1); err != nil {
		return err
	}
	tab := w.resolveOriginTab(o.src)
	if tab == nil {
		return errors.New("no active tab")
	}
	sessionID := uuid.NewString()
	promptFile, err := w.writeClaudePrompt(sessionID, prompt)
	if err != nil {
		return err
	}
	alias := o.alias
	if dir != "" {
		laneID := w.resolveLaneInTab(tab, "")
		if laneID == "" {
			return errors.New("no active lane")
		}
		groupID := uuid.NewString()
		_ = w.pub.Send(msg.T("tab", tab.id, "inbox"), &msg.MsgTabCreatePaneGroupInLane{
			LaneID: laneID, Title: alias, GroupID: groupID, WorkingDir: dir,
		})
		w.trackGroupWorktree(groupID, dir, o.branch)
	} else {
		alias = w.generateUniqueAlias()
		_ = w.pub.Send(msg.T("tab", tab.id, "inbox"), &msg.MsgTabCreateStackedPane{Title: alias})
	}
	o.alias = alias
	w.resCounts.panes++
	w.restoreFocusAfterCreate(o.src)
	w.persistToKV()
	w.scheduleClaudeLaunchMsg(onboardLaunch(alias, sessionID, promptFile, dir, o.name))
	fmt.Fprintf(o.out, "\n[rysh] template %s: pane %q, starting claude\n", o.name, alias)
	if dir != "" {
		fmt.Fprintf(o.out, "  in a new worktree %s on %s; merge back when done: ##worktree merge %s\n", dir, o.branch, o.branch)
	}
	return nil
}

// AddSchedule adds the template's ##cron line. Some ##cron refusals (the job
// limit) are only printed, so the job list itself decides: no new job is a
// failure, which keeps ##onboard statusAware.
func (o *onboardOpener) AddSchedule(_ context.Context, spec, prompt string) error {
	name := "onboard-" + o.name
	if o.w.cron == nil {
		return fmt.Errorf("the %s schedule was not added: no scheduler in this workspace", name)
	}
	before := len(o.w.cron.jobs)
	o.w.cronAdd(o.out, fmt.Sprintf("%s %q --pane %s %s", name, spec, o.alias, prompt))
	if len(o.w.cron.jobs) != before+1 || o.w.findCronJob(name) == nil {
		return fmt.Errorf("the %s schedule was not added", name)
	}
	return nil
}
