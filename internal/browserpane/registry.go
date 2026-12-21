// SPDX-License-Identifier: Apache-2.0

// Package browserpane keeps ONE browser per pane for the whole session
// process (design 120 S1). The web pane (internal/web, what a viewer on the
// web UI or a phone watches) and the headless agent executor
// (internal/actors HeadlessBrowserActor, what the agent drives) both Acquire
// the pane; whichever comes first launches, the other attaches to the same
// browser, so a viewer sees exactly what the agent does.
//
// Who EXECUTES an agent's browser_action is unchanged: the headless actor,
// or the desktop app's own view. This package only makes the browser shared,
// and holds the pane's control lock and watcher list:
//
//	control  "agent" until a viewer takes it explicitly ("user:<holder>").
//	         Viewer input needs it. While a viewer holds it the agent's actions
//	         are refused with a visible error, never queued, and no other viewer
//	         can take it. The holder releases it (the web server also releases
//	         it when the holder disconnects). Nothing expires on a timer.
//	watchers who has the pane open, for the watcher indicator (B-7).
package browserpane

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
)

// Browser is what the registry shares: *cdp.Browser in production.
type Browser interface {
	Do(action string, params json.RawMessage) (json.RawMessage, string, error)
	Close()
}

// ErrOtherProfile: the pane's browser runs another profile. The caller
// decides whether to release its own lease and reopen.
var ErrOtherProfile = errors.New("browser pane: the pane's browser runs another profile")

// Default is the session process's registry.
var Default = New()

// Registry is safe for concurrent use. The zero value is not; use New.
type Registry struct {
	mu    sync.Mutex
	panes map[string]*entry
	ctl   map[string]string // pane -> control holder; absent = the agent
	watch map[string]map[string]int
	exec  map[string]int // pane -> headless executor claims
}

type entry struct {
	profile string
	refs    int
	ready   chan struct{} // closed when the launch finished (b or err set)
	b       Browser
	err     error
}

// New returns an empty registry.
func New() *Registry {
	return &Registry{
		panes: map[string]*entry{},
		ctl:   map[string]string{},
		watch: map[string]map[string]int{},
		exec:  map[string]int{},
	}
}

// Lease is one holder's share of a pane's browser.
type Lease struct {
	r      *Registry
	paneID string
	e      *entry
	once   sync.Once
}

// Acquire returns a lease on paneID's browser, launching it with launch when
// the pane has none. Concurrent acquirers wait for one launch. A failed launch
// is returned to every waiter and the pane is forgotten, so a later Acquire
// launches afresh.
func (r *Registry) Acquire(paneID, profile string, launch func() (Browser, error)) (*Lease, error) {
	r.mu.Lock()
	e, ok := r.panes[paneID]
	if ok && e.profile != profile {
		r.mu.Unlock()
		return nil, ErrOtherProfile
	}
	if !ok {
		e = &entry{profile: profile, ready: make(chan struct{})}
		r.panes[paneID] = e
		e.refs++
		r.mu.Unlock()

		b, err := launch()
		r.mu.Lock()
		e.b, e.err = b, err
		if err != nil {
			delete(r.panes, paneID)
		}
		close(e.ready)
		r.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &Lease{r: r, paneID: paneID, e: e}, nil
	}
	e.refs++
	r.mu.Unlock()

	<-e.ready
	if e.err != nil {
		return nil, e.err
	}
	return &Lease{r: r, paneID: paneID, e: e}, nil
}

// Browser is the shared browser.
func (l *Lease) Browser() Browser { return l.e.b }

// Release gives the lease back; the last release closes the browser and
// forgets the pane's control lock. A second call is a no-op.
func (l *Lease) Release() {
	l.once.Do(func() {
		r := l.r
		r.mu.Lock()
		l.e.refs--
		last := l.e.refs <= 0 && r.panes[l.paneID] == l.e
		if last {
			delete(r.panes, l.paneID)
			delete(r.ctl, l.paneID)
		}
		r.mu.Unlock()
		if last && l.e.b != nil {
			l.e.b.Close()
		}
	})
}

// Has reports whether paneID has a live (or launching) browser.
func (r *Registry) Has(paneID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.panes[paneID]
	return ok
}

// AgentMayAct reports whether an agent action may run on paneID now.
func (r *Registry) AgentMayAct(paneID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if h := r.ctl[paneID]; h != "" {
		return fmt.Errorf("browser pane is under user control (%s) — the agent can act again once the viewer releases it", h)
	}
	return nil
}

// TakeControl gives holder the pane's control lock. It is refused while
// another viewer holds it; the holder taking it again is a no-op.
func (r *Registry) TakeControl(paneID, holder string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if h := r.ctl[paneID]; h != "" && h != holder {
		return fmt.Errorf("browser pane control is already taken by another viewer (%s)", h)
	}
	r.ctl[paneID] = holder
	return nil
}

// UserInput reports whether holder's input may reach the pane's browser: only
// the control holder's may.
func (r *Registry) UserInput(paneID, holder string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch h := r.ctl[paneID]; h {
	case holder:
		return nil
	case "":
		return fmt.Errorf("take control of the browser pane before sending input — the agent is driving it")
	default:
		return fmt.Errorf("browser pane is under the control of another viewer (%s)", h)
	}
}

// ReleaseControl hands control back to the agent if holder has it.
func (r *Registry) ReleaseControl(paneID, holder string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ctl[paneID] == holder {
		delete(r.ctl, paneID)
	}
}

// ReleaseHolders hands every pane whose holder match accepts back to the
// agent and returns those panes, sorted.
func (r *Registry) ReleaseHolders(match func(holder string) bool) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for paneID, h := range r.ctl {
		if match(h) {
			delete(r.ctl, paneID)
			out = append(out, paneID)
		}
	}
	sort.Strings(out)
	return out
}

// Controller names who drives paneID: "agent" or "user:<holder>".
func (r *Registry) Controller(paneID string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if h := r.ctl[paneID]; h != "" {
		return "user:" + h
	}
	return "agent"
}

// Watch records watcher as watching paneID until the returned func is called
// (refcounted per watcher: two tabs of one device count once).
func (r *Registry) Watch(paneID, watcher string) func() {
	r.mu.Lock()
	if r.watch[paneID] == nil {
		r.watch[paneID] = map[string]int{}
	}
	r.watch[paneID][watcher]++
	r.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			w := r.watch[paneID]
			if w == nil {
				return
			}
			if w[watcher]--; w[watcher] <= 0 {
				delete(w, watcher)
			}
			if len(w) == 0 {
				delete(r.watch, paneID)
			}
		})
	}
}

// Watchers lists who watches paneID, sorted.
func (r *Registry) Watchers(paneID string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.watch[paneID]))
	for w := range r.watch[paneID] {
		out = append(out, w)
	}
	sort.Strings(out)
	return out
}

// ClaimAgentExecutor records that the headless agent executor answers
// paneID's browser_action requests until the returned func is called, so the
// web server does not answer them too (one executor per pane). A second call
// of the func is a no-op.
func (r *Registry) ClaimAgentExecutor(paneID string) func() {
	r.mu.Lock()
	r.exec[paneID]++
	r.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			if r.exec[paneID]--; r.exec[paneID] <= 0 {
				delete(r.exec, paneID)
			}
		})
	}
}

// HasAgentExecutor reports whether a headless executor answers paneID.
func (r *Registry) HasAgentExecutor(paneID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.exec[paneID] > 0
}
