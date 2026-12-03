// SPDX-License-Identifier: Apache-2.0

// Package ownports is the session process's list of its own listening ports:
// the web UI doors and the bus. A rysh browser must never open them (design
// 120 B-4): a page in a browser pane that could reach the session's own API
// is a page that could drive the session. Listeners Register on start and
// call the returned func on stop; browsers Subscribe to keep their intercept
// patterns current.
//
// A leaf package on purpose: bus, web and cdp all import it, and it imports
// nothing of rysh.
package ownports

import (
	"sort"
	"sync"
)

var (
	mu   sync.Mutex
	refs = map[int]int{}
	subs = map[int]func([]int){}
	next int
)

// Register adds port (refcounted: two owners of one port keep it until both
// unregister). The returned func removes this registration; calling it again
// is a no-op. Port 0 or below is ignored.
func Register(port int) func() {
	if port <= 0 {
		return func() {}
	}
	mu.Lock()
	refs[port]++
	notify := snapshotSubsLocked()
	ports := portsLocked()
	mu.Unlock()
	tell(notify, ports)

	var once sync.Once
	return func() {
		once.Do(func() {
			mu.Lock()
			if refs[port]--; refs[port] <= 0 {
				delete(refs, port)
			}
			notify := snapshotSubsLocked()
			ports := portsLocked()
			mu.Unlock()
			tell(notify, ports)
		})
	}
}

// Has reports whether port is one of the session's own listeners.
func Has(port int) bool {
	mu.Lock()
	defer mu.Unlock()
	return refs[port] > 0
}

// Ports returns the registered ports, ascending.
func Ports() []int {
	mu.Lock()
	defer mu.Unlock()
	return portsLocked()
}

// Subscribe calls fn with the full port list after every change, until the
// returned func is called. fn runs on the registering goroutine, outside the
// lock.
func Subscribe(fn func([]int)) func() {
	mu.Lock()
	next++
	id := next
	subs[id] = fn
	mu.Unlock()
	return func() {
		mu.Lock()
		delete(subs, id)
		mu.Unlock()
	}
}

func portsLocked() []int {
	out := make([]int, 0, len(refs))
	for p := range refs {
		out = append(out, p)
	}
	sort.Ints(out)
	return out
}

func snapshotSubsLocked() []func([]int) {
	out := make([]func([]int), 0, len(subs))
	for _, fn := range subs {
		out = append(out, fn)
	}
	return out
}

func tell(fns []func([]int), ports []int) {
	for _, fn := range fns {
		fn(append([]int(nil), ports...))
	}
}
