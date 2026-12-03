// SPDX-License-Identifier: Apache-2.0

package timeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Watcher tells a listener that a watched pane's timeline changed: the web
// door's timeline_changed, so a client fetches on it instead of polling. Only
// panes a client has read are watched, each for a lease after its last read.
// Unlike the review watcher it does not wait for a change to settle — an
// agent's timeline is read while it moves — so a busy pane is told at most
// once per poll.
type Watcher struct {
	mu     sync.Mutex
	fp     func(pane string) (string, bool)
	notify func(pane string)
	lease  time.Duration
	now    func() time.Time
	panes  map[string]*watchedPane
}

type watchedPane struct {
	until   time.Time
	last    string
	seeded  bool
	touched bool
}

// NewWatcher watches with fp: a pane's fingerprint, false when the pane is
// gone (its watch ends).
func NewWatcher(fp func(pane string) (string, bool), lease time.Duration) *Watcher {
	return &Watcher{fp: fp, lease: lease, now: time.Now, panes: map[string]*watchedPane{}}
}

// SetNotify sets the listener.
func (w *Watcher) SetNotify(fn func(pane string)) {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.notify = fn
	w.mu.Unlock()
}

// Lease starts or extends a pane's watch (on every read of its timeline).
func (w *Watcher) Lease(pane string) {
	if w == nil || pane == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	p := w.panes[pane]
	if p == nil {
		p = &watchedPane{}
		w.panes[pane] = p
	}
	p.until = w.now().Add(w.lease)
}

// Touch marks a watched pane changed by something its fingerprint does not
// see (the daemon's own event, a remote pane's screen); told at the next poll.
func (w *Watcher) Touch(pane string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	if p := w.panes[pane]; p != nil {
		p.touched = true
	}
	w.mu.Unlock()
}

// Watching reports whether a pane is under a lease.
func (w *Watcher) Watching(pane string) bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.panes[pane] != nil
}

// Poll checks every leased pane once; fp and notify run outside the lock.
func (w *Watcher) Poll() {
	if w == nil {
		return
	}
	w.mu.Lock()
	now := w.now()
	var ids []string
	for id, p := range w.panes {
		if now.After(p.until) {
			delete(w.panes, id)
			continue
		}
		ids = append(ids, id)
	}
	w.mu.Unlock()
	sort.Strings(ids)
	var tell []string
	for _, id := range ids {
		fp, ok := w.fp(id)
		w.mu.Lock()
		p := w.panes[id]
		switch {
		case p == nil:
		case !ok:
			delete(w.panes, id)
		default:
			if p.touched || (p.seeded && fp != p.last) {
				tell = append(tell, id)
			}
			p.last, p.seeded, p.touched = fp, true, false
		}
		w.mu.Unlock()
	}
	w.mu.Lock()
	notify := w.notify
	w.mu.Unlock()
	for _, id := range tell {
		if notify != nil {
			notify(id)
		}
	}
}

// Run polls every interval until ctx ends; nothing is read for a pane nobody
// leased.
func (w *Watcher) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.Poll()
		}
	}
}

// SessionFingerprint is a cheap summary of a session's files: the size and
// mtime of its transcript and of each subagent transcript. "" when the
// transcript is not there.
func SessionFingerprint(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return ""
	}
	h := sha256.New()
	fmt.Fprintf(h, "%d\x00%d\x00", st.Size(), st.ModTime().UnixNano())
	subs, _ := filepath.Glob(filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents", "agent-*.jsonl"))
	sort.Strings(subs)
	for _, s := range subs {
		if fi, err := os.Stat(s); err == nil {
			fmt.Fprintf(h, "%s\x00%d\x00%d\x00", filepath.Base(s), fi.Size(), fi.ModTime().UnixNano())
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}
