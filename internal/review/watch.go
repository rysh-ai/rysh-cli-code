// SPDX-License-Identifier: Apache-2.0

package review

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Fingerprint is a cheap summary of a worktree: HEAD, the status list and the
// size and mtime of every path in it. It changes whenever the diff against
// any base can — including a second edit to an already-modified file, which
// leaves the status list alone. Gitignored files are not in it. Read-only
// like every other read here: GIT_OPTIONAL_LOCKS=0 keeps status from
// refreshing the index, and the repo's -c overrides keep it from running a
// filter or fsmonitor.
func Fingerprint(ctx context.Context, dir string) (string, error) {
	r, err := open(ctx, dir)
	if err != nil {
		return "", err
	}
	head, err := r.git(ctx, []int{1}, "rev-parse", "--verify", "-q", "HEAD") // 1: no commit yet
	if err != nil {
		return "", err
	}
	st, err := r.git(ctx, nil, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames", "--ignore-submodules=dirty")
	if err != nil {
		return "", err
	}
	h := sha256.New()
	h.Write(head)
	h.Write([]byte{0})
	h.Write(st)
	for _, rec := range splitZ(st) {
		if len(rec) < 4 {
			continue
		}
		p := rec[3:]
		if fi, err := os.Lstat(filepath.Join(r.top, filepath.FromSlash(p))); err == nil {
			fmt.Fprintf(h, "%s\x00%d\x00%d\x00", p, fi.Size(), fi.ModTime().UnixNano())
		} else {
			fmt.Fprintf(h, "%s\x00-\x00", p)
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:32], nil
}

// Watcher tells a listener that a watched pane's worktree changed: the web
// panel's diff_changed. It polls only panes a panel has read, each for a
// lease after its last read, so nothing runs for a pane nobody is looking at.
// A change is told once it has settled (the same fingerprint on two polls),
// or after maxWait while it keeps moving, so a build rewriting files neither
// floods the panel nor leaves it stale.
type Watcher struct {
	mu      sync.Mutex
	fp      func(ctx context.Context, paneID string) (string, error)
	notify  func(paneID string)
	lease   time.Duration
	maxWait time.Duration
	panes   map[string]*watched
}

type watched struct {
	until  time.Time // lease end
	last   string    // fingerprint last seen
	seeded bool
	since  time.Time // first unsettled change not yet told; zero = none
	fails  int       // consecutive transient fingerprint errors
}

// watchMaxFails is how many polls in a row may fail transiently (a git
// killed or timed out on a busy machine) before a pane is dropped.
const watchMaxFails = 3

// permanentWatchErr is an error waiting will not fix: the pane is gone or
// has no repository.
func permanentWatchErr(err error) bool {
	return errors.Is(err, ErrPaneGone) || errors.Is(err, ErrNoWorktree) || errors.Is(err, ErrNotARepo)
}

// NewWatcher watches with fp; a pane is watched for lease after its last
// Touch, and a change still settling is told after maxWait at the latest.
func NewWatcher(fp func(ctx context.Context, paneID string) (string, error), lease, maxWait time.Duration) *Watcher {
	return &Watcher{fp: fp, lease: lease, maxWait: maxWait, panes: map[string]*watched{}}
}

// SetNotify sets the one listener; a later call replaces it, so a restarted
// web server does not leave its predecessor listening. Called outside the lock.
func (w *Watcher) SetNotify(f func(paneID string)) {
	w.mu.Lock()
	w.notify = f
	w.mu.Unlock()
}

// Touch starts or extends watching paneID. seed is the fingerprint the
// reader's view was taken at ("" = unknown: the first poll seeds); a seed
// also clears a change not yet told, which that read already shows.
func (w *Watcher) Touch(paneID, seed string, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	e := w.panes[paneID]
	if e == nil {
		e = &watched{}
		w.panes[paneID] = e
	}
	e.until = now.Add(w.lease)
	if seed != "" {
		e.last, e.seeded, e.since = seed, true, time.Time{}
	}
}

// Watching lists the watched panes, sorted.
func (w *Watcher) Watching() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	ids := make([]string, 0, len(w.panes))
	for id := range w.panes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// Poll checks every watched pane once. A pane past its lease, or one that can
// no longer be read (gone, no worktree), is dropped.
func (w *Watcher) Poll(ctx context.Context, now time.Time) {
	w.mu.Lock()
	ids := make([]string, 0, len(w.panes))
	for id, e := range w.panes {
		if now.After(e.until) {
			delete(w.panes, id)
			continue
		}
		ids = append(ids, id)
	}
	w.mu.Unlock()
	sort.Strings(ids)

	for _, id := range ids {
		v, err := w.fp(ctx, id)
		w.mu.Lock()
		e := w.panes[id]
		tell := false
		switch {
		case e == nil:
		case err != nil:
			if e.fails++; permanentWatchErr(err) || e.fails >= watchMaxFails {
				delete(w.panes, id)
			}
		case !e.seeded:
			e.fails = 0
			e.last, e.seeded = v, true
		case v != e.last:
			e.fails = 0
			e.last = v
			if e.since.IsZero() {
				e.since = now
			}
			if now.Sub(e.since) >= w.maxWait {
				tell, e.since = true, time.Time{}
			}
		case !e.since.IsZero():
			e.fails = 0
			tell, e.since = true, time.Time{}
		default:
			e.fails = 0
		}
		notify := w.notify
		w.mu.Unlock()
		if tell && notify != nil {
			notify(id)
		}
	}
}

// Run polls every interval until ctx ends.
func (w *Watcher) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			w.Poll(ctx, now)
		}
	}
}
