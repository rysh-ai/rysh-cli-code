// SPDX-License-Identifier: Apache-2.0

package mcpserve

// events.go — pane-state events for `rysh mcp serve --http` (T3-5): what an
// outside agent would otherwise learn by polling list_panes. The hub re-reads
// the session only while someone listens, classifies every pane exactly as
// list_panes does, and hands each change to its subscribers (the SSE streams
// and the webhooks).
//
// An event names a pane and its state; it never carries screen text, output,
// histories or meta.

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// Event is one change in the session's panes.
type Event struct {
	Type   string    `json:"type"` // pane_state | pane_added | pane_removed
	Pane   string    `json:"pane"`
	Name   string    `json:"name,omitempty"` // given-name, else title
	Kind   string    `json:"kind,omitempty"`
	From   string    `json:"from,omitempty"`
	To     string    `json:"to,omitempty"`
	Reason string    `json:"reason,omitempty"`
	Time   time.Time `json:"time"`
}

// PaneView is what the hub remembers of a pane between two reads.
type PaneView struct {
	Pane, Name, Kind, State, Reason string
}

// DiffPanes lists what changed from prev to cur: state changes first, then
// added panes, then removed ones, each group in pane-id order.
func DiffPanes(prev, cur map[string]PaneView) []Event {
	var changed, added, removed []Event
	for id, c := range cur {
		p, ok := prev[id]
		switch {
		case !ok:
			added = append(added, Event{Type: "pane_added", Pane: id, Name: c.Name, Kind: c.Kind, To: c.State, Reason: c.Reason})
		case p.State != c.State:
			changed = append(changed, Event{Type: "pane_state", Pane: id, Name: c.Name, Kind: c.Kind, From: p.State, To: c.State, Reason: c.Reason})
		}
	}
	for id, p := range prev {
		if _, ok := cur[id]; !ok {
			removed = append(removed, Event{Type: "pane_removed", Pane: id, Name: p.Name, Kind: p.Kind, From: p.State})
		}
	}
	var out []Event
	for _, g := range [][]Event{changed, added, removed} {
		sort.Slice(g, func(i, j int) bool { return g[i].Pane < g[j].Pane })
		out = append(out, g...)
	}
	return out
}

// hubBuffer is how many events a slow subscriber may fall behind before the
// newest are dropped for it; the session never waits on a listener.
const hubBuffer = 64

// Hub fans pane-state events out to its subscribers.
type Hub struct {
	t    *Tools
	poll time.Duration

	mu   sync.Mutex
	next int
	subs map[int]chan Event
}

func NewHub(t *Tools, poll time.Duration) *Hub {
	if poll <= 0 {
		poll = time.Second
	}
	return &Hub{t: t, poll: poll, subs: map[int]chan Event{}}
}

// Subscribe returns a channel of events and its cancel.
func (h *Hub) Subscribe() (<-chan Event, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	id := h.next
	h.next++
	ch := make(chan Event, hubBuffer)
	h.subs[id] = ch
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			h.mu.Lock()
			delete(h.subs, id)
			h.mu.Unlock()
		})
	}
}

func (h *Hub) listening() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs) > 0
}

func (h *Hub) publish(e Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ch := range h.subs {
		select {
		case ch <- e:
		default:
		}
	}
}

// Run reads the session every poll while anyone listens, until ctx ends. The
// first read after a quiet spell is a baseline: it emits nothing.
func (h *Hub) Run(ctx context.Context) {
	tick := time.NewTicker(h.poll)
	defer tick.Stop()
	var prev map[string]PaneView
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if !h.listening() {
			prev = nil
			continue
		}
		cur, err := h.read(ctx)
		if err != nil {
			continue // a daemon that does not answer is not a change
		}
		if prev != nil {
			now := time.Now().UTC()
			for _, e := range DiffPanes(prev, cur) {
				e.Time = now
				h.publish(e)
			}
		}
		prev = cur
	}
}

// read classifies every pane that list_panes would show (archived ones are
// left out, as there).
func (h *Hub) read(ctx context.Context) (map[string]PaneView, error) {
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	snap, err := h.t.b.Snapshot(rctx)
	if err != nil {
		return nil, err
	}
	out := map[string]PaneView{}
	for _, p := range allPanes(snap) {
		if strings.TrimSpace(p.Meta[metaPaneArchived]) != "" {
			continue
		}
		st, why := h.t.classify(rctx, p)
		out[p.ID] = PaneView{Pane: p.ID, Name: paneLabel(p), Kind: paneKind(p), State: st, Reason: why}
	}
	return out, nil
}

func paneLabel(p domain.PaneSnapshot) string {
	if n := publicGivenName(p); n != "" {
		return n
	}
	return p.Title
}

// PaneLabelForEvents is the name an event (and a webhook body) gives a pane.
func PaneLabelForEvents(p domain.PaneSnapshot) string { return paneLabel(p) }
