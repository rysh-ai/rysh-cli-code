// SPDX-License-Identifier: Apache-2.0

package timeline

import (
	"sort"
	"strconv"
	"sync"
	"time"
)

// DefaultPerPane is how many daemon events a pane keeps.
const DefaultPerPane = 200

// Recorder keeps the daemon's own timeline events per pane — what no
// transcript holds: the approvals the daemon held, and when a pane started or
// stopped waiting for a person. In memory only; a restart starts it empty.
// Safe for concurrent use; a nil Recorder records nothing.
type Recorder struct {
	mu     sync.Mutex
	max    int
	seq    uint64
	byPane map[string][]Event
	onAdd  func(pane string)
}

// SetOnAdd sets a listener told (outside the lock) which pane got an event.
func (r *Recorder) SetOnAdd(fn func(pane string)) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.onAdd = fn
	r.mu.Unlock()
}

// Daemon is the process's recorder: pane actors write to it, the timeline
// readers (##pane timeline, the web door) read it.
var Daemon = NewRecorder(DefaultPerPane)

// NewRecorder keeps up to perPane events per pane (the newest).
func NewRecorder(perPane int) *Recorder {
	if perPane <= 0 {
		perPane = DefaultPerPane
	}
	return &Recorder{max: perPane, byPane: map[string][]Event{}}
}

// Add records one event for a pane. ID, Source and Agent are set here; At
// defaults to now.
func (r *Recorder) Add(pane string, e Event) {
	if r == nil || pane == "" {
		return
	}
	r.mu.Lock()
	r.seq++
	e.ID = "rysh:" + strconv.FormatUint(r.seq, 10)
	e.Source, e.Agent = SourceRysh, AgentMain
	if e.At == 0 {
		e.At = time.Now().UnixMilli()
	}
	evs := append(r.byPane[pane], e)
	if len(evs) > r.max {
		evs = append([]Event(nil), evs[len(evs)-r.max:]...)
	}
	r.byPane[pane] = evs
	onAdd := r.onAdd
	r.mu.Unlock()
	if onAdd != nil {
		onAdd(pane)
	}
}

// Events returns a copy of a pane's events, oldest first.
func (r *Recorder) Events(pane string) []Event {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.byPane[pane]) == 0 {
		return nil
	}
	return append([]Event(nil), r.byPane[pane]...)
}

// Forget drops a removed pane's events.
func (r *Recorder) Forget(pane string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.byPane, pane)
}

// Merge orders two feeds by time into one; on a tie a's event comes first.
func Merge(a, b []Event) []Event {
	out := make([]Event, 0, len(a)+len(b))
	out = append(out, a...)
	out = append(out, b...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].At < out[j].At })
	return out
}
