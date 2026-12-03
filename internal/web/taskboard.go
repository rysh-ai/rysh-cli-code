// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/taskboard"
)

// Task board (row TB; root out/cli-core-tb-api.md): every change to a task, by
// any agent or person, goes to every client as a `task_changed` frame with
// the whole task and its revision (monotonic per task: a client drops a frame
// older than what it has). `##task list --json` is the first load and the
// resync after a reconnect. See docs/ws-protocol.md §2.12.

func taskChangedFrame(t taskboard.Task, rev uint64) ([]byte, error) {
	return json.Marshal(map[string]any{
		"type": "task_changed",
		"data": map[string]any{"task": t, "rev": rev},
	})
}

// watchTaskBoard forwards task changes to all clients.
func (s *Server) watchTaskBoard() {
	if s.nc == nil {
		return
	}
	js, err := s.nc.JetStream()
	if err != nil {
		return
	}
	store, err := taskboard.Open(js, s.sessionName)
	if err != nil {
		s.logger.Error("task board: cannot open", "err", err)
		return
	}
	stop, err := store.Watch(func(t taskboard.Task, rev uint64) {
		if data, err := taskChangedFrame(t, rev); err == nil {
			s.hub.sendAll(data)
		}
	})
	if err != nil {
		s.logger.Error("task board: cannot watch", "err", err)
		return
	}
	s.taskWatchStop = stop
}

// windowActor is the app window's actor on the task board: the session owner,
// who is the one login behind /ws.
const windowActor = "user:owner"

type taskParams struct {
	RequestID string `json:"request_id"`
	Verb      string `json:"verb"`
	ID        string `json:"id"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	To        string `json:"to"`
	Note      string `json:"note"`
	Filter    string `json:"filter"`
	// SC-E2 workspace verbs.
	Sandbox  string `json:"sandbox"`
	Setup    bool   `json:"setup"`
	NoScript bool   `json:"no_script"`
}

type taskReply struct {
	RequestID string `json:"request_id"`
	// Lines is a workspace verb's output (SC-E2).
	Lines []string         `json:"lines,omitempty"`
	Tasks []taskboard.Task `json:"tasks,omitempty"`
	Task  *taskboard.Task  `json:"task,omitempty"`
	Error string           `json:"error,omitempty"`
	// Noop: the caller already held it (a second window of the same owner).
	Noop bool `json:"noop,omitempty"`
}

var taskNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

// taskActorOf reads a hand-off target from the window: an explicit
// pane:<id> or user:<name>, else a bare name is a person. A pane id becomes a
// NATS subject token, so only a plain id is accepted.
func taskActorOf(to string) (string, error) {
	to = strings.TrimPrefix(strings.TrimSpace(to), "@")
	kind, name := "user", to
	if k, n, ok := strings.Cut(to, ":"); ok && (k == "pane" || k == "user") {
		kind, name = k, n
	}
	if !taskNameRe.MatchString(name) || (kind == "pane" && strings.ContainsAny(name, ".")) {
		return "", fmt.Errorf("%q is not a pane id or a name", to)
	}
	return kind + ":" + name, nil
}

// runTaskCommand is one task_command from the window, against the store.
func runTaskCommand(st *taskboard.Store, me string, p taskParams) taskReply {
	r := taskReply{RequestID: p.RequestID}
	one := func(t taskboard.Task, err error) taskReply {
		if errors.Is(err, taskboard.ErrAlreadyYours) {
			r.Task, r.Noop = &t, true
			return r
		}
		if err != nil {
			r.Error = err.Error()
			return r
		}
		r.Task = &t
		return r
	}
	switch p.Verb {
	case "list":
		list, err := st.List()
		if err != nil {
			r.Error = err.Error()
			return r
		}
		r.Tasks = []taskboard.Task{}
		for _, t := range list {
			switch p.Filter {
			case "mine":
				if t.ClaimedBy != me && t.OfferedTo != me {
					continue
				}
			case "open":
				if t.State != taskboard.StateOpen && !(t.State == taskboard.StateOffered && t.OfferedTo == me) {
					continue
				}
			}
			r.Tasks = append(r.Tasks, t)
		}
		return r
	case "show":
		t, _, err := st.Get(p.ID)
		return one(t, err)
	case "add":
		return one(st.Add(p.Title, p.Body, me))
	case "claim":
		return one(st.Claim(p.ID, me))
	case "release":
		return one(st.Release(p.ID, me))
	case "done":
		return one(st.Done(p.ID, me))
	case "handoff":
		if strings.TrimSpace(p.To) == "" {
			r.Error = "handoff needs to"
			return r
		}
		to, err := taskActorOf(p.To)
		if err != nil {
			r.Error = err.Error()
			return r
		}
		return one(st.Offer(p.ID, me, to))
	case "withdraw":
		return one(st.Withdraw(p.ID, me))
	}
	r.Error = "task_command takes list, show, add, claim, release, handoff, withdraw or done"
	return r
}

// taskWorkspaceVerb: new, start, archive and restore open panes, type scripts and remove worktrees, so they are the
// workspace's to run (SC-E2), not the store's.
func taskWorkspaceVerb(v string) bool {
	return v == "new" || v == "start" || v == "archive" || v == "restore"
}

// loggedInDoorVerbs are the workspace verbs the session owner may also run from a logged-in door (the phone,
// C5-REMOTE; security-lead ledger 484): that door can already type `##task new` and `##task archive` into a pane,
// archive still refuses unless every worktree is clean, and both run only the trusted workspace.yaml scripts.
// start and restore stay on the owner door.
var loggedInDoorVerbs = map[string]bool{"new": true, "archive": true}

// remoteTaskLoginMaxAge bounds how old the login behind a remote task verb may be (ledger 484 Q1-2, as Approve):
// the token itself lives AccessTokenTTL, but a phone that signed in weeks ago signs in again first.
const remoteTaskLoginMaxAge = 12 * time.Hour

// taskWorkspaceGate refuses a workspace verb from any client but the desktop app on its private door, except the
// loggedInDoorVerbs from a client whose login was issued to the session owner (the web login's own username)
// within remoteTaskLoginMaxAge.
func taskWorkspaceGate(ownerDoor bool, login jwtClaims, owner, verb string, now time.Time) string {
	switch {
	case ownerDoor:
		return ""
	case !loggedInDoorVerbs[verb]:
		return "owner_door_only: " + verb + " runs only from the desktop app on this machine"
	case login.Sub == "" || owner == "" || login.Sub != owner:
		return "not_session_owner: " + verb + " runs only for the session owner's own login"
	case now.Sub(time.Unix(login.Iat, 0)) > remoteTaskLoginMaxAge:
		return "stale_login: sign in again to " + verb + " from here (the login is older than 12 hours)"
	}
	return ""
}

func taskWorkspaceMsg(p taskParams) msg.MsgTaskWorkspaceCommand {
	return msg.MsgTaskWorkspaceCommand{Verb: p.Verb, ID: p.ID, Title: p.Title, Sandbox: p.Sandbox, Setup: p.Setup, NoScript: p.NoScript}
}

// taskWorkspaceTimeout bounds a start (worktrees, env copy) or an archive.
const taskWorkspaceTimeout = 2 * time.Minute

// handleTaskCommand answers task_command for the ORIGINATING client only.
func (s *Server) handleTaskCommand(c *wsClient, data json.RawMessage) {
	var p taskParams
	_ = json.Unmarshal(data, &p)
	reply := func(r taskReply) {
		if frame, err := json.Marshal(map[string]any{"type": "task_reply", "data": r}); err == nil {
			s.hub.sendWhere(frame, func(x *wsClient) bool { return x == c })
		}
	}
	if taskWorkspaceVerb(p.Verb) {
		if why := taskWorkspaceGate(c.ownerDoor, c.login, s.LoginUsername(), p.Verb, time.Now()); why != "" {
			if !c.ownerDoor {
				s.logger.Warn("web: task verb refused on the logged-in door", "verb", p.Verb, "task", p.ID, "why", strings.SplitN(why, ":", 2)[0])
			}
			reply(taskReply{RequestID: p.RequestID, Error: why})
			return
		}
		if !c.ownerDoor {
			// ledger 484 Q1-5: one audit line per remote verb; the id only, never a title or script.
			s.logger.Info("web: task verb from the logged-in door", "verb", p.Verb, "task", p.ID)
		}
		if s.pub == nil {
			reply(taskReply{RequestID: p.RequestID, Error: "the task board needs the session's message bus"})
			return
		}
		pub, m := s.pub, taskWorkspaceMsg(p)
		go func() {
			res, err := pub.Request(msg.T("ws", "inbox"), &m, taskWorkspaceTimeout)
			r, ok := res.(*msg.MsgTaskWorkspaceReply)
			if err != nil || !ok {
				reply(taskReply{RequestID: p.RequestID, Error: "the daemon did not answer the task command"})
				return
			}
			reply(taskReply{RequestID: p.RequestID, Lines: r.Lines, Error: r.Error})
		}()
		return
	}
	if s.nc == nil {
		reply(taskReply{RequestID: p.RequestID, Error: "the task board needs the session's message bus"})
		return
	}
	js, err := s.nc.JetStream()
	if err != nil {
		reply(taskReply{RequestID: p.RequestID, Error: err.Error()})
		return
	}
	st, err := taskboard.Open(js, s.sessionName)
	if err != nil {
		reply(taskReply{RequestID: p.RequestID, Error: err.Error()})
		return
	}
	r := runTaskCommand(st, windowActor, p)
	if p.Verb == "handoff" && r.Error == "" && r.Task != nil && s.pub != nil {
		if id, ok := strings.CutPrefix(r.Task.OfferedTo, "pane:"); ok {
			_ = s.pub.SendPaneRyshOutput(id, "\n[task] "+windowActor+" handed you "+r.Task.ID+": "+r.Task.Title+
				prefixNote(p.Note)+" (claim it: ##task claim "+r.Task.ID+")\n")
		}
	}
	reply(r)
}

func prefixNote(n string) string {
	if strings.TrimSpace(n) == "" {
		return ""
	}
	return " — " + n
}
