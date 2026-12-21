// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/trigger"
)

// ISSUE-BROWSE: ##trigger issues lists the open issues of the ticket
// triggers' repositories and projects, read with each trigger's
// --reply-token. Reads run off the mailbox: the command answers from a cache
// and starts a read when the cache is missing, stale or --refresh asks.
// ##trigger assign assigns one issue to a trigger's --assignee; the host's
// webhook then fires the trigger (TICKET-ASSIGN).

const (
	// triggerIssuesFresh is how long a list is served without a new read.
	triggerIssuesFresh = time.Minute
	// triggerIssuesRefreshMin is the least time between two reads, even
	// with --refresh: the list route is open to read-only viewers
	// (security-lead 16137 LOW-1).
	triggerIssuesRefreshMin = 15 * time.Second
	// triggerIssuesTimeout bounds one trigger's read.
	triggerIssuesTimeout = 30 * time.Second
)

// listableSources have an issue list.
var listableSources = []string{trigger.SourceGitHubIssues, trigger.SourceGitLabIssues, trigger.SourceForgejoIssues, trigger.SourceAzureDevOps}

// triggerIssueHost lists and assigns issues; *trigger.Reporter in production.
type triggerIssueHost interface {
	ListIssues(ctx context.Context, s trigger.Spec, token []byte) ([]trigger.OpenIssue, error)
	Assign(ctx context.Context, s trigger.Spec, ref string, token []byte) (string, error)
}

// triggerIssuesMsg carries a finished list back into the mailbox.
type triggerIssuesMsg struct {
	name   string
	issues []trigger.OpenIssue
	err    error
	at     time.Time
}

// issueCacheEntry is one trigger's last list.
type issueCacheEntry struct {
	issues     []trigger.OpenIssue
	err        string
	at         time.Time
	refreshing bool
}

func (w *WorkspaceActor) issueHost() triggerIssueHost {
	if w.triggerIssueHost != nil {
		return w.triggerIssueHost
	}
	return trigger.NewReporter()
}

// handleTriggerIssuesMsg stores a finished list.
func (w *WorkspaceActor) handleTriggerIssuesMsg(m *triggerIssuesMsg) {
	if w.issueCache == nil {
		w.issueCache = map[string]*issueCacheEntry{}
	}
	e := &issueCacheEntry{issues: m.issues, at: m.at}
	if m.err != nil {
		e.err = m.err.Error()
	}
	w.issueCache[m.name] = e
}

type issueHostJSON struct {
	Trigger    string `json:"trigger"`
	Source     string `json:"source"`
	Where      string `json:"where"`
	Assign     bool   `json:"assign"`
	Assignee   string `json:"assignee,omitempty"`
	Refreshing bool   `json:"refreshing"`
	Error      string `json:"error,omitempty"`
	FetchedAt  string `json:"fetched_at,omitempty"`
}

type issueJSON struct {
	Trigger string `json:"trigger"`
	trigger.OpenIssue
}

// triggerIssues is ##trigger issues [--json] [--refresh].
func (w *WorkspaceActor) triggerIssues(out *strings.Builder, args []string) {
	asJSON, refresh := slices.Contains(args, "--json"), slices.Contains(args, "--refresh")
	if w.issueCache == nil {
		w.issueCache = map[string]*issueCacheEntry{}
	}
	now := w.cronClock()
	hosts, issues := []issueHostJSON{}, []issueJSON{}
	for _, t := range w.triggers.state.Triggers {
		if t.Spec == nil || !slices.Contains(listableSources, t.Spec.Source) {
			continue
		}
		spec, ok := trigger.ReadSpec(w.triggerDir(), t.Name)
		if !ok {
			continue
		}
		h := issueHostJSON{Trigger: t.Name, Source: spec.Source, Where: spec.Repo, Assignee: spec.Assignee}
		h.Assign = spec.ReplyToken != "" && trigger.CanAssign(spec, "#1") == nil
		e := w.issueCache[t.Name]
		if e == nil {
			e = &issueCacheEntry{}
			w.issueCache[t.Name] = e
		}
		if spec.ReplyToken == "" {
			h.Error = "no read token: add the trigger again with --reply-token <##secret NAME>"
			hosts = append(hosts, h)
			continue
		}
		if age := now.Sub(e.at); !e.refreshing && (e.at.IsZero() || age > triggerIssuesFresh || refresh && age >= triggerIssuesRefreshMin) {
			if token, err := w.triggerSecretFrom(t.Target, spec.ReplyToken); err != nil {
				e.err = "read token: " + err.Error()
			} else {
				e.refreshing = true
				w.triggerListIssues(t.Name, spec, token)
			}
		}
		h.Refreshing, h.Error = e.refreshing, e.err
		if !e.at.IsZero() {
			h.FetchedAt = e.at.UTC().Format(time.RFC3339)
		}
		hosts = append(hosts, h)
		for _, i := range e.issues {
			issues = append(issues, issueJSON{Trigger: t.Name, OpenIssue: i})
		}
	}
	if asJSON {
		b, _ := json.Marshal(map[string]any{"hosts": hosts, "issues": issues})
		out.Write(b)
		return
	}
	if len(hosts) == 0 {
		out.WriteString("\n[trigger] no ticket trigger with an issue list (GitHub, GitLab, Forgejo or Azure DevOps with --repo)\n")
		return
	}
	for _, h := range hosts {
		state := h.Error
		if h.Refreshing {
			state = "reading…"
		}
		fmt.Fprintf(out, "\n%s · %s %s %s\n", h.Trigger, h.Source, h.Where, state)
		for _, i := range issues {
			if i.Trigger == h.Trigger {
				fmt.Fprintf(out, "  %-6s %s  %s\n", i.Ref, i.Title, i.URL)
			}
		}
	}
}

// triggerListIssues reads one trigger's list off the mailbox.
func (w *WorkspaceActor) triggerListIssues(name string, spec trigger.Spec, token []byte) {
	host := w.issueHost()
	send := w.triggerIssuesSend
	if send == nil {
		self, system := w.selfPID, w.actorSystem
		send = func(m *triggerIssuesMsg) {
			if self != nil && system != nil {
				system.Root.Send(self, m)
			}
		}
	}
	clock := w.cronClock
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), triggerIssuesTimeout)
		defer cancel()
		list, err := host.ListIssues(ctx, spec, token)
		send(&triggerIssuesMsg{name: name, issues: list, err: err, at: clock()})
	}()
}

// triggerAssign is ##trigger assign <name> <#n> [--json]. Every refusal
// happens before the token is read.
func (w *WorkspaceActor) triggerAssign(out *strings.Builder, args []string) {
	const usage = "##trigger assign <name> <#issue> [--json]"
	refuse := func(format string, a ...any) {
		m := fmt.Sprintf(format, a...)
		fmt.Fprintf(out, "\n[trigger] %s\n", m)
		w.failRysh("%s", m)
	}
	asJSON := slices.Contains(args, "--json")
	args = slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "--json" })
	if len(args) != 2 {
		refuse("usage: %s", usage)
		return
	}
	name, ref := args[0], args[1]
	t := w.findTrigger(name)
	if t == nil {
		refuse("no trigger named %q", name)
		return
	}
	spec, ok := trigger.ReadSpec(w.triggerDir(), name)
	if t.Spec == nil || !ok {
		refuse("%q is not a ticket trigger", name)
		return
	}
	if err := trigger.CanAssign(spec, ref); err != nil {
		refuse("%v", err)
		return
	}
	if spec.ReplyToken == "" {
		refuse("%q has no write token: rm it and add it again with --reply-token <##secret NAME>", name)
		return
	}
	if err := w.triggerReplyLimit.Allow(name+" assign "+ref, w.cronClock()); err != nil {
		refuse("%v", err)
		return
	}
	token, err := w.triggerSecretFrom(t.Target, spec.ReplyToken)
	if err != nil {
		refuse("write token: %v", err)
		return
	}
	host := w.issueHost()
	send := w.triggerReplySend
	if send == nil {
		self, system := w.selfPID, w.actorSystem
		send = func(m *triggerReplyMsg) {
			if self != nil && system != nil {
				system.Root.Send(self, m)
			}
		}
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), triggerReplyTimeout)
		defer cancel()
		sum, err := host.Assign(ctx, spec, ref, token)
		send(&triggerReplyMsg{name: name, kind: "assign", ref: ref, summary: sum, err: err})
	}()
	if asJSON {
		b, _ := json.Marshal(map[string]string{"status": "sending", "trigger": name, "ref": ref})
		out.Write(b)
		return
	}
	fmt.Fprintf(out, "\n[trigger] assigning %s %s to %s — the trigger fires when the host delivers the assignment; ##trigger logs %s shows the result\n", spec.Repo, ref, spec.Assignee, name)
}
