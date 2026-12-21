// SPDX-License-Identifier: Apache-2.0

package agentic

import (
	"context"
	"testing"
	"time"
)

// cli-core LOW (MEM-HOSTED read): the actor gives the whole recall step 2 s,
// so a slow auto-recall must not eat the memory read's time. Deterministic
// (cli-core LOW b): auto-recall waits until the memory read has run, so a
// provider that reads memory only after auto-recall reaches the deadline and
// loses the block.
func TestRecallWithMemoryDoesNotWaitOnSemanticRecall(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	memDone := make(chan struct{})
	var semanticSawMemory bool
	semantic := func(ctx context.Context, _ string) string {
		select {
		case <-memDone:
			semanticSawMemory = true
		case <-ctx.Done():
		}
		return ""
	}
	memory := func(ctx context.Context, _ string) string {
		defer close(memDone)
		if ctx.Err() != nil {
			return ""
		}
		return "What you remember:\n- [f-1a2b] Has a dog."
	}
	got := recallWithMemory(semantic, memory)(ctx, "hi")
	if !semanticSawMemory || got != "What you remember:\n- [f-1a2b] Has a dog." {
		t.Errorf("recall = %q (memory ran beside auto-recall: %v), want the memory block read beside it", got, semanticSawMemory)
	}
	fast := recallWithMemory(func(context.Context, string) string { return "A" }, func(context.Context, string) string { return "B" })
	if got := fast(context.Background(), "hi"); got != "A\n\nB" {
		t.Errorf("join order = %q, want auto-recall then memory", got)
	}
}

// cli-core LOW a: a memory read that does not heed ctx (the pane snapshot
// lookup has its own bus timeout) must not hold the turn start past the
// recall deadline: the provider returns auto-recall alone at the deadline.
func TestRecallWithMemoryStopsAtTheRecallDeadline(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	semantic := func(context.Context, string) string { return "A" }
	memory := func(context.Context, string) string {
		select { // ignores ctx, as a bus request with its own timeout does
		case <-release:
		case <-time.After(10 * time.Second):
		}
		return "B"
	}
	done := make(chan string, 1)
	go func() { done <- recallWithMemory(semantic, memory)(ctx, "hi") }()
	select {
	case got := <-done:
		if got != "A" {
			t.Errorf("recall at the deadline = %q, want auto-recall alone", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the provider waited on a memory read past the recall deadline")
	}
}
