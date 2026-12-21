// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package actors

import (
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// A foreground-program change must reach snapshot-driven clients. The desktop
// app's and the SH-1 share relay's ?stream=1 sockets re-read the layout
// snapshot (which carries each pane's program) only on ws.layoutDirty; before
// the fix a program change published pane.<id>.process alone, so the relay
// never learned that a pane had started claude (SH-1 dev proof r3, 2026-12-18).

func programDirtyPane(t *testing.T) (*PaneActor, *nats.Subscription) {
	t.Helper()
	nc := startInProcessNATS(t)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	sub, err := nc.SubscribeSync(msg.T("ws", "layoutDirty"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := nc.Flush(); err != nil {
		t.Fatalf("flush subscription: %v", err)
	}
	return &PaneActor{id: "prog-dirty-pane", pub: pub}, sub
}

func TestProgramTransitionSignalsLayoutDirty(t *testing.T) {
	p, sub := programDirtyPane(t)
	// This test process's own group stands in for a program in the foreground.
	p.syncForegroundProgram(syscall.Getpgrp())
	if p.Program() == "" {
		t.Fatal("no program resolved for the test's own process group")
	}
	if _, err := sub.NextMsg(2 * time.Second); err != nil {
		t.Fatalf("no ws.layoutDirty after the pane's foreground program changed: %v", err)
	}
}

// A program that flaps (a loop of short commands) coalesces: at most one signal
// per programDirtyAfter of the burst (plus the window's edges), and at least one.
// The bound comes from the burst's measured length, so load does not flake it,
// and uses minDirtyWindow, not the fix's own constant, so it builds on RED code.
// minDirtyWindow is a floor under programDirtyAfter: no debounce shorter than
// this coalesces a burst.
const minDirtyWindow = 100 * time.Millisecond

func TestProgramFlappingCoalescesLayoutDirty(t *testing.T) {
	p, sub := programDirtyPane(t)
	pg := syscall.Getpgrp()
	start := time.Now()
	for i := 0; i < 20; i++ {
		p.syncForegroundProgram(pg)
		p.syncForegroundProgram(-1)
	}
	burst := time.Since(start)
	n := 0
	for {
		if _, err := sub.NextMsg(1500 * time.Millisecond); err != nil {
			break
		}
		n++
	}
	if most := int(burst/minDirtyWindow) + 2; n < 1 || n > most {
		t.Fatalf("%d ws.layoutDirty signals for 40 program changes in a %v burst; want 1..%d", n, burst, most)
	}
}
