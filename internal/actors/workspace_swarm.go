// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/autoplan"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/multirepo"
	"github.com/rysh-ai/rysh-cli-code/internal/provider"
	"github.com/rysh-ai/rysh-cli-code/internal/taskboard"
	"github.com/rysh-ai/rysh-cli-code/internal/webauto"
)

// ---------------------------------------------------------------------------
// SWARM b (sprint 0.2.30 row D, design 141): `##swarm <n> [--review <who>]
// <prompt>`. The planner seat splits the goal into n parts with disjoint
// scopes (autoplan.SplitGoal); only a valid split becomes tasks, each added,
// claimed and started through the same board and ##task start code, so each
// part runs in its own worktree and pane. When every part is done (the
// ##task done hook, or ##swarm status) one merger task is added and started
// with the merge job, the scope check and the review it hands to.
//
// The swarm's record (its parts, the split and the merger) is a file under
// <rysh dir>/swarms, so a restart keeps it. No new permission or network
// path: the planner seat is the one ##auto plan: uses.
// ---------------------------------------------------------------------------

// swarmPlanTimeout bounds the planner seat's split (one answer + one repair).
const swarmPlanTimeout = 5 * time.Minute

type swarmRecord struct {
	ID      string         `json:"id"`
	Goal    string         `json:"goal"`
	Pane    string         `json:"pane"`
	Me      string         `json:"me"`
	Review  string         `json:"review,omitempty"`
	Repos   []string       `json:"repos"`
	Split   autoplan.Split `json:"split"`
	Parts   []string       `json:"parts"`
	Merger  string         `json:"merger,omitempty"`
	Created time.Time      `json:"created"`
}

// swarmSplitMsg carries the planner's answer back to the mailbox.
type swarmSplitMsg struct {
	args  autoplan.SwarmArgs
	pane  string
	me    string
	repos []string
	split autoplan.Split
	err   error
}

func (w *WorkspaceActor) handleSwarmCommand(out *strings.Builder, srcPane string, args []string) error {
	o := ryshWriter(out)
	if len(args) > 0 && args[0] == "status" {
		return w.swarmStatus(out)
	}
	a, err := autoplan.ParseSwarmArgs(args)
	if err != nil {
		o.Usage(autoplan.SwarmUsage)
		return err
	}
	if _, err := w.taskStore(); err != nil {
		return err
	}
	repos, err := multirepo.Resolve([]string{w.baseDir()})
	if err != nil {
		return fmt.Errorf("##swarm needs the session's git repo: %w", err)
	}
	roots := make([]string, len(repos))
	for i, r := range repos {
		roots[i] = r.Root
	}
	me := "pane:" + srcPane
	planner := w.swarmPlannerSeat(srcPane)
	plan := func() *swarmSplitMsg {
		ctx, cancel := context.WithTimeout(context.Background(), swarmPlanTimeout)
		defer cancel()
		sp, err := autoplan.SplitGoal(ctx, planner, a.Goal, a.N)
		return &swarmSplitMsg{args: a, pane: srcPane, me: me, repos: roots, split: sp, err: err}
	}
	if w.swarmInline {
		return w.onSwarmSplit(out, plan())
	}
	o.Row("[swarm] asking the planner seat for %d parts; the tasks follow here", a.N)
	self, system := w.selfPID, w.actorSystem
	go func() { system.Root.Send(self, plan()) }()
	return nil
}

// swarmPlannerSeat is the planner seat: the strong model ##auto's judge uses,
// behind SecretNAT (the prompt carries the user's goal).
func (w *WorkspaceActor) swarmPlannerSeat(srcPane string) autoplan.Planner {
	if w.swarmPlanner != nil {
		return w.swarmPlanner()
	}
	return &swarmSeat{p: seatUsageProvider(w.pub, srcPane, msg.SeatPlanner,
		w.snatSimpleProvider(provider.NewOverride(judgeConfig(w.cfg), webauto.DefaultJudgeModel, "")))}
}

type swarmSeat struct{ p provider.Provider }

func (s *swarmSeat) Ask(ctx context.Context, prompt string) (string, error) {
	return s.p.Complete(ctx, prompt)
}

// handleSwarmSplit is the mailbox end of an async ##swarm.
func (w *WorkspaceActor) handleSwarmSplit(m *swarmSplitMsg) {
	var out strings.Builder
	if err := w.onSwarmSplit(&out, m); err != nil {
		out.WriteString("[swarm] " + err.Error() + "\n")
	}
	if w.pub != nil {
		_ = w.pub.SendPaneRyshOutput(m.pane, "\n"+out.String())
	}
}

// onSwarmSplit turns a valid split into started tasks and keeps the record.
func (w *WorkspaceActor) onSwarmSplit(out *strings.Builder, m *swarmSplitMsg) error {
	o := ryshWriter(out)
	if m.err != nil {
		return fmt.Errorf("swarm not started, no task made: %w", m.err)
	}
	if m.split.GiveUp != "" {
		return fmt.Errorf("swarm not started: the planner gave up: %s", m.split.GiveUp)
	}
	s, err := w.taskStore()
	if err != nil {
		return err
	}
	repos, err := multirepo.Resolve(m.repos)
	if err != nil {
		return err
	}
	ids, err := autoplan.CreateTasks(context.Background(), &swarmSink{s: s, me: m.me, repos: repos}, m.split)
	if err != nil {
		if len(ids) > 0 {
			o.Row("[swarm] made before the error (not started): %s", strings.Join(ids, " "))
		}
		return err
	}
	rec := &swarmRecord{ID: newSwarmID(), Goal: m.args.Goal, Pane: m.pane, Me: m.me, Review: m.args.Review,
		Repos: m.repos, Split: m.split, Parts: ids, Created: time.Now().UTC()}
	if err := w.saveSwarm(rec); err != nil {
		return err
	}
	o.Row("[swarm] %s: %d parts", rec.ID, len(ids))
	for i, id := range ids {
		pt := m.split.Parts[i]
		o.Row("  %s %s  scope %s", id, pt.Title, strings.Join(pt.Scope, ", "))
		if err := w.swarmStartTask(out, m.pane, m.me, id); err != nil {
			o.Row("  %s not started: %v (##task start %s)", id, err, id)
		}
	}
	o.Row("[swarm] the merger task starts when every part is done (##swarm status)")
	return nil
}

func (w *WorkspaceActor) swarmStartTask(out *strings.Builder, srcPane, me, id string) error {
	if w.swarmStart != nil {
		return w.swarmStart(out, srcPane, me, id)
	}
	return w.handleTaskCommandAs(out, srcPane, me, []string{"start", id})
}

// swarmSink adds and claims one task per part for the swarm's owner.
type swarmSink struct {
	s     *taskboard.Store
	me    string
	repos []taskboard.TaskRepo
}

func (k *swarmSink) Add(_ context.Context, title, body string, _ []string) (string, error) {
	t, err := k.s.AddWithRepos(title, body, k.me, k.repos)
	if err != nil {
		return "", err
	}
	if _, err := k.s.Claim(t.ID, k.me); err != nil {
		return t.ID, err
	}
	return t.ID, nil
}

// swarmPartDone runs after a ##task done: a swarm whose parts are now all
// done gets its merger.
func (w *WorkspaceActor) swarmPartDone(id string) {
	recs, err := w.loadSwarms()
	if err != nil {
		return
	}
	for _, rec := range recs {
		for _, p := range rec.Parts {
			if p == id {
				var out strings.Builder
				if w.swarmMaybeMerge(&out, rec) && w.pub != nil {
					_ = w.pub.SendPaneRyshOutput(rec.Pane, "\n"+out.String())
				}
			}
		}
	}
}

// swarmMaybeMerge adds and starts the merger once, when every part is done.
func (w *WorkspaceActor) swarmMaybeMerge(out *strings.Builder, rec *swarmRecord) bool {
	if rec.Merger != "" {
		return false
	}
	s, err := w.taskStore()
	if err != nil {
		return false
	}
	state := func(id string) string {
		t, _, err := s.Get(id)
		if err != nil {
			return ""
		}
		return t.State
	}
	if !autoplan.MergeReady(rec.Parts, state) {
		return false
	}
	o := ryshWriter(out)
	repos, err := multirepo.Resolve(rec.Repos)
	if err != nil {
		o.Row("[swarm] %s: merger not started: %v", rec.ID, err)
		return true
	}
	title, body := autoplan.MergerTask(rec.Split, rec.Parts, rec.Review)
	id, err := (&swarmSink{s: s, me: rec.Me, repos: repos}).Add(context.Background(), title, body, nil)
	if err != nil {
		o.Row("[swarm] %s: merger not made: %v", rec.ID, err)
		return true
	}
	rec.Merger = id
	if err := w.saveSwarm(rec); err != nil {
		o.Row("[swarm] %s: merger %s made, record not kept: %v", rec.ID, id, err)
	}
	o.Row("[swarm] %s: every part done; merger %s", rec.ID, id)
	if err := w.swarmStartTask(out, rec.Pane, rec.Me, id); err != nil {
		o.Row("  %s not started: %v (##task start %s)", id, err, id)
	}
	return true
}

func (w *WorkspaceActor) swarmStatus(out *strings.Builder) error {
	o := ryshWriter(out)
	recs, err := w.loadSwarms()
	if err != nil {
		return err
	}
	o.Header(fmt.Sprintf("swarms (%d)", len(recs)))
	for _, rec := range recs {
		w.swarmMaybeMerge(out, rec)
		m := "merger not started"
		if rec.Merger != "" {
			m = "merger " + rec.Merger
		}
		o.Row("%s  %d parts (%s)  %s  %s", rec.ID, len(rec.Parts), strings.Join(rec.Parts, " "), m, clipLine(rec.Goal, 60))
	}
	return nil
}

func clipLine(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func (w *WorkspaceActor) swarmDir() (string, error) {
	if w.cfg.RyshDir == "" {
		return "", errors.New("##swarm needs the session's rysh dir")
	}
	return filepath.Join(w.cfg.RyshDir, "swarms"), nil
}

func (w *WorkspaceActor) saveSwarm(rec *swarmRecord) error {
	dir, err := w.swarmDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	p := filepath.Join(dir, rec.ID+".json")
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func (w *WorkspaceActor) loadSwarms() ([]*swarmRecord, error) {
	dir, err := w.swarmDir()
	if err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var recs []*swarmRecord
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var rec swarmRecord
		if json.Unmarshal(b, &rec) == nil && rec.ID != "" {
			recs = append(recs, &rec)
		}
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].Created.Before(recs[j].Created) })
	return recs, nil
}

func newSwarmID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return "sw-" + hex.EncodeToString(b)
}
