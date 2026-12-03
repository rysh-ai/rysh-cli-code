// SPDX-License-Identifier: Apache-2.0

// Package taskboard is the session's task board (row TB; API root
// out/cli-core-tb-api.md): tasks that agents and people claim and hand off
// with @mentions. Every change is a compare-and-swap on the task's JetStream
// KV revision, so a claim is atomic across goroutines and processes: of any
// number of concurrent claims of an open task exactly one wins.
package taskboard

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

// Task states.
const (
	StateOpen    = "open"
	StateClaimed = "claimed"
	StateOffered = "offered"
	StateDone    = "done"
)

// maxHistory caps a task's history (the newest events are kept).
const maxHistory = 100

// maxRetries bounds a compare-and-swap loop under contention.
const maxRetries = 200

// Event is one change in a task's history.
type Event struct {
	At time.Time `json:"at"`
	By string    `json:"by"`
	Op string    `json:"op"`
	To string    `json:"to,omitempty"`
}

// Task is one board item. Actors are "pane:<id>" or "user:<name>".
type Task struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Body      string    `json:"body,omitempty"`
	State     string    `json:"state"`
	ClaimedBy string    `json:"claimed_by,omitempty"`
	OfferedTo string    `json:"offered_to,omitempty"`
	OfferedBy string    `json:"offered_by,omitempty"`
	CreatedBy string    `json:"created_by"`
	Mentions  []string  `json:"mentions,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
	History   []Event   `json:"history"`
	// Repos is a multi-repo task's repos (G8): one worktree each, one review.
	Repos []TaskRepo `json:"repos,omitempty"`
	// ArchivedAt and ArchivedBy mark an archived workspace (SC-E2): its worktrees are removed, its branches kept.
	// Archive is a field beside the claim state, which it does not change.
	ArchivedAt time.Time `json:"archived_at,omitzero"`
	ArchivedBy string    `json:"archived_by,omitempty"`
}

// TaskRepo is one repo of a multi-repo task (G8). Root is set when the task
// is added; Base, Branch and Worktree when it is started.
type TaskRepo struct {
	Root     string `json:"root"`
	Base     string `json:"base,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Worktree string `json:"worktree,omitempty"`
	// Copied lists the env files the workspace copy put into Worktree (SC-E2), so approve can refuse to commit
	// them and archive can delete exactly them.
	Copied []string `json:"copied,omitempty"`
}

// ClaimError is a claim that lost: the task is held by By, or offered to
// OfferedTo.
type ClaimError struct{ By, OfferedTo string }

func (e *ClaimError) Error() string {
	if e.OfferedTo != "" {
		return "offered to " + e.OfferedTo
	}
	return "already claimed by " + e.By
}

// ErrAlreadyYours is a claim of a task the caller already holds: the task is
// returned with it, and nothing changed.
var ErrAlreadyYours = errors.New("already yours")

// Store is the board over one KV bucket.
type Store struct {
	kv  nats.KeyValue
	now func() time.Time
}

var bucketSafe = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// Open opens (creating if needed) the board of a session.
func Open(js nats.JetStreamContext, session string) (*Store, error) {
	bucket := "taskboard-" + bucketSafe.ReplaceAllString(session, "_")
	kv, err := js.KeyValue(bucket)
	if errors.Is(err, nats.ErrBucketNotFound) {
		kv, err = js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, History: 1})
		if errors.Is(err, nats.ErrStreamNameAlreadyInUse) {
			kv, err = js.KeyValue(bucket) // another process created it first
		}
	}
	if err != nil {
		return nil, fmt.Errorf("task board %s: %w", bucket, err)
	}
	return &Store{kv: kv, now: func() time.Time { return time.Now().UTC() }}, nil
}

func key(id string) string { return "task." + id }

var idRe = regexp.MustCompile(`^t-[0-9a-f]{12}$`)

func newID() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "t-" + hex.EncodeToString(b), nil
}

// Add creates an open task.
func (s *Store) Add(title, body, by string) (Task, error) {
	return s.AddWithRepos(title, body, by, nil)
}

// AddWithRepos creates an open task over repos (G8; nil for a plain task).
func (s *Store) AddWithRepos(title, body, by string, repos []TaskRepo) (Task, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return Task{}, errors.New("a task needs a title")
	}
	id, err := newID()
	if err != nil {
		return Task{}, err
	}
	now := s.now()
	t := Task{ID: id, Title: title, Body: body, State: StateOpen, CreatedBy: by,
		Mentions: Mentions(title + "\n" + body), UpdatedAt: now,
		History: []Event{{At: now, By: by, Op: "add"}}, Repos: repos}
	data, err := json.Marshal(t)
	if err != nil {
		return Task{}, err
	}
	if _, err := s.kv.Create(key(id), data); err != nil {
		return Task{}, err
	}
	return t, nil
}

// Get reads a task and its KV revision.
func (s *Store) Get(id string) (Task, uint64, error) {
	if !idRe.MatchString(id) {
		return Task{}, 0, fmt.Errorf("%q is not a task id", id)
	}
	e, err := s.kv.Get(key(id))
	if errors.Is(err, nats.ErrKeyNotFound) {
		return Task{}, 0, fmt.Errorf("no task %s", id)
	}
	if err != nil {
		return Task{}, 0, err
	}
	var t Task
	if err := json.Unmarshal(e.Value(), &t); err != nil {
		return Task{}, 0, fmt.Errorf("task %s: %w", id, err)
	}
	return t, e.Revision(), nil
}

// errNoChange makes mutate return the task as it is, without a write.
var errNoChange = errors.New("no change")

// mutate applies fn to the current task and writes it back only if nobody
// changed it since it was read; on a conflict it re-reads and tries again.
func (s *Store) mutate(id string, fn func(t *Task) error) (Task, error) {
	for i := 0; i < maxRetries; i++ {
		t, rev, err := s.Get(id)
		if err != nil {
			return Task{}, err
		}
		if err := fn(&t); err != nil {
			if errors.Is(err, errNoChange) {
				return t, nil
			}
			return t, err
		}
		t.UpdatedAt = s.now()
		if len(t.History) > maxHistory {
			t.History = t.History[len(t.History)-maxHistory:]
		}
		data, err := json.Marshal(t)
		if err != nil {
			return Task{}, err
		}
		if _, err := s.kv.Update(key(id), data, rev); err != nil {
			if conflict(err) {
				continue
			}
			return Task{}, err
		}
		return t, nil
	}
	return Task{}, fmt.Errorf("task %s: too much contention, try again", id)
}

// conflict reports whether an Update lost the compare-and-swap.
func conflict(err error) bool {
	var apiErr *nats.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode == nats.JSErrCodeStreamWrongLastSequence
}

func (s *Store) event(t *Task, by, op, to string) {
	t.History = append(t.History, Event{At: s.now(), By: by, Op: op, To: to})
}

// Claim takes a task for who: an open task, or one offered to who. Claiming
// your own claim again is a no-op.
func (s *Store) Claim(id, who string) (Task, error) {
	return s.mutate(id, func(t *Task) error {
		switch t.State {
		case StateOpen:
		case StateDone:
			return fmt.Errorf("task %s is done", id)
		case StateClaimed:
			if t.ClaimedBy == who {
				return ErrAlreadyYours
			}
			return &ClaimError{By: t.ClaimedBy}
		case StateOffered:
			if t.OfferedTo != who {
				return &ClaimError{OfferedTo: t.OfferedTo}
			}
		default:
			return fmt.Errorf("task %s is in an unknown state %q", id, t.State)
		}
		t.State, t.ClaimedBy, t.OfferedTo, t.OfferedBy = StateClaimed, who, "", ""
		s.event(t, who, "claim", "")
		return nil
	})
}

// SetRepos records a started multi-repo task's worktrees (G8): the claimant
// only, and only for the repos the task already names, in the same order.
func (s *Store) SetRepos(id, who string, repos []TaskRepo) (Task, error) {
	return s.mutate(id, func(t *Task) error {
		if t.State != StateClaimed || t.ClaimedBy != who {
			return fmt.Errorf("task %s: only its claimant can start it", id)
		}
		if len(repos) != len(t.Repos) {
			return fmt.Errorf("task %s names %d repos, not %d", id, len(t.Repos), len(repos))
		}
		for i := range repos {
			if repos[i].Root != t.Repos[i].Root {
				return fmt.Errorf("task %s: repo %d is %s, not %s", id, i+1, t.Repos[i].Root, repos[i].Root)
			}
		}
		t.Repos = repos
		s.event(t, who, "start", "")
		return nil
	})
}

func (s *Store) byClaimant(id, who, op string, fn func(t *Task)) (Task, error) {
	return s.mutate(id, func(t *Task) error {
		if t.State != StateClaimed || t.ClaimedBy != who {
			return fmt.Errorf("only the claimant can %s task %s", op, id)
		}
		fn(t)
		return nil
	})
}

// Release gives a claimed task back (open).
func (s *Store) Release(id, who string) (Task, error) {
	return s.byClaimant(id, who, "release", func(t *Task) {
		t.State, t.ClaimedBy = StateOpen, ""
		s.event(t, who, "release", "")
	})
}

// Offer hands a claimed task off to another actor, who alone may claim it.
func (s *Store) Offer(id, from, to string) (Task, error) {
	if strings.TrimSpace(to) == "" || to == from {
		return Task{}, errors.New("hand off to someone else")
	}
	return s.byClaimant(id, from, "hand off", func(t *Task) {
		t.State, t.ClaimedBy, t.OfferedTo, t.OfferedBy = StateOffered, "", to, from
		s.event(t, from, "offer", to)
	})
}

// Withdraw takes back an offer the caller made, before it is claimed: a
// typo'd @name or a pane that closed must not strand the task. The offerer
// holds it again.
func (s *Store) Withdraw(id, who string) (Task, error) {
	return s.mutate(id, func(t *Task) error {
		if t.State != StateOffered || t.OfferedBy != who {
			return fmt.Errorf("only the one who offered task %s can withdraw the offer", id)
		}
		t.State, t.ClaimedBy, t.OfferedTo, t.OfferedBy = StateClaimed, who, "", ""
		s.event(t, who, "withdraw", "")
		return nil
	})
}

// Done finishes a claimed task.
func (s *Store) Done(id, who string) (Task, error) {
	return s.byClaimant(id, who, "finish", func(t *Task) {
		t.State = StateDone
		s.event(t, who, "done", "")
	})
}

// List returns every task, newest change first.
func (s *Store) List() ([]Task, error) {
	keys, err := s.kv.Keys()
	if errors.Is(err, nats.ErrNoKeysFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Task
	for _, k := range keys {
		t, _, err := s.Get(strings.TrimPrefix(k, "task."))
		if err != nil {
			slog.Warn("taskboard: a task could not be read; it is left out of the list", "key", k, "err", err)
			continue
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, nil
}

var mentionRe = regexp.MustCompile(`(^|[^\w@])@([A-Za-z0-9][A-Za-z0-9_.-]{0,63})`)

// Mentions lists the distinct @names in text, in order: not e-mail
// addresses, not "@@x".
func Mentions(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range mentionRe.FindAllStringSubmatch(text, -1) {
		n := strings.TrimRight(m[2], ".-")
		if n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// Watch calls fn for every later change to any task, with the task's KV
// revision (it only grows). stop ends the watch.
func (s *Store) Watch(fn func(t Task, rev uint64)) (stop func(), err error) {
	w, err := s.kv.WatchAll(nats.UpdatesOnly())
	if err != nil {
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case e, ok := <-w.Updates():
				if !ok {
					return
				}
				if e == nil || e.Operation() != nats.KeyValuePut {
					continue
				}
				var t Task
				if json.Unmarshal(e.Value(), &t) == nil {
					fn(t, e.Revision())
				}
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(done)
			_ = w.Stop()
		})
	}, nil
}

// The board's columns (SC-E2, out/surpass-e2-design.md decision 1).
const (
	StatusBacklog    = "backlog"
	StatusInProgress = "in_progress"
	StatusInReview   = "in_review"
	StatusDone       = "done"
	StatusArchived   = "archived"
)

// Status is the board column of t; inReview is whether its review is open.
func Status(t Task, inReview bool) string {
	switch {
	case !t.ArchivedAt.IsZero():
		return StatusArchived
	case t.State == StateDone:
		return StatusDone
	case t.State == StateClaimed && inReview:
		return StatusInReview
	case t.State == StateClaimed:
		return StatusInProgress
	}
	return StatusBacklog
}

// mayArchive is the archive and restore rule: the holder, or anyone once the task is done.
func mayArchive(t *Task, who, op string) error {
	if t.State == StateDone || (t.State == StateClaimed && t.ClaimedBy == who) {
		return nil
	}
	return fmt.Errorf("task %s: only its claimant can %s it (anyone can once it is done)", t.ID, op)
}

// Archive records that who archived the task's workspace, with repos as they are after the worktrees went.
func (s *Store) Archive(id, who string, repos []TaskRepo) (Task, error) {
	return s.mutate(id, func(t *Task) error {
		if err := mayArchive(t, who, "archive"); err != nil {
			return err
		}
		if !t.ArchivedAt.IsZero() {
			return fmt.Errorf("task %s is already archived", id)
		}
		if repos != nil {
			if err := sameRoots(t, repos); err != nil {
				return err
			}
			t.Repos = repos
		}
		t.ArchivedAt, t.ArchivedBy = s.now(), who
		s.event(t, who, "archive", "")
		return nil
	})
}

// Restore clears the archive, with repos as they are after the worktrees came back.
func (s *Store) Restore(id, who string, repos []TaskRepo) (Task, error) {
	return s.mutate(id, func(t *Task) error {
		if err := mayArchive(t, who, "restore"); err != nil {
			return err
		}
		if t.ArchivedAt.IsZero() {
			return fmt.Errorf("task %s is not archived", id)
		}
		if repos != nil {
			if err := sameRoots(t, repos); err != nil {
				return err
			}
			t.Repos = repos
		}
		t.ArchivedAt, t.ArchivedBy = time.Time{}, ""
		s.event(t, who, "restore", "")
		return nil
	})
}

func sameRoots(t *Task, repos []TaskRepo) error {
	if len(repos) != len(t.Repos) {
		return fmt.Errorf("task %s names %d repos, not %d", t.ID, len(t.Repos), len(repos))
	}
	for i := range repos {
		if repos[i].Root != t.Repos[i].Root {
			return fmt.Errorf("task %s: repo %d is %s, not %s", t.ID, i+1, t.Repos[i].Root, repos[i].Root)
		}
	}
	return nil
}
