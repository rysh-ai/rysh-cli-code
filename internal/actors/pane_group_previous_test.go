// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// TUI-PREV (sprint 0.2.22, founder feature request): in stack mode, 's' jumps to
// the pane that was active in THIS stack before the current one (Alt+Tab style)
// and 's' again jumps back. Each pane group remembers its own previous pane, by
// id, so reordering (ctrl+y) does not change which pane it means. j/k, digits
// and a mouse click all update it. A previous pane that was closed, moved out
// or hidden makes 's' do nothing.

func activeLetter(g *PaneGroupActor) string { return g.paneRefs[g.activePane].id[:1] }

func TestStackPrevious_TogglesBetweenTheLastTwo(t *testing.T) {
	g := newTestGroup(4, 0) // a active
	g.stackedPaneSelect(2)  // a -> c
	g.applyStackDirection(msg.DirLast)
	if got := activeLetter(g); got != "a" {
		t.Fatalf("after s: active %q, want a", got)
	}
	g.applyStackDirection(msg.DirLast)
	if got := activeLetter(g); got != "c" {
		t.Fatalf("after s s: active %q, want c (toggles back)", got)
	}
	if got := order(g); got != "abcd" {
		t.Fatalf("order = %q, want unchanged abcd", got)
	}
}

func TestStackPrevious_JKUpdateIt(t *testing.T) {
	g := newTestGroup(3, 0)
	g.applyStackDirection(msg.DirNext) // a -> b
	g.applyStackDirection(msg.DirNext) // b -> c
	g.applyStackDirection(msg.DirLast)
	if got := activeLetter(g); got != "b" {
		t.Fatalf("after j j s: active %q, want b", got)
	}
	g.applyStackDirection(msg.DirPrev) // b -> a
	g.applyStackDirection(msg.DirLast)
	if got := activeLetter(g); got != "b" {
		t.Fatalf("after k s: active %q, want b", got)
	}
}

func TestStackPrevious_MouseFocusUpdatesIt(t *testing.T) {
	g := newTestGroup(3, 1)            // b active
	g.focusPaneByID(paneIDForIndex(2)) // click c's title bar
	g.applyStackDirection(msg.DirLast)
	if got := activeLetter(g); got != "b" {
		t.Fatalf("after click c, s: active %q, want b", got)
	}
}

func TestStackPrevious_SamePaneDoesNotOverwriteIt(t *testing.T) {
	g := newTestGroup(3, 0)
	g.stackedPaneSelect(1)             // a -> b
	g.stackedPaneSelect(1)             // b again: previous stays a
	g.focusPaneByID(paneIDForIndex(1)) // focus restore on b: previous stays a
	g.applyStackDirection(msg.DirLast)
	if got := activeLetter(g); got != "a" {
		t.Fatalf("active %q, want a", got)
	}
}

func TestStackPrevious_FollowsThePaneThroughAMove(t *testing.T) {
	g := newTestGroup(3, 0)
	g.stackedPaneSelect(2) // a -> c
	g.moveStackedPaneUp()  // c moves up: order acb, c still active
	g.moveStackedPaneUp()  // order cab
	g.applyStackDirection(msg.DirLast)
	if got := activeLetter(g); got != "a" {
		t.Fatalf("active %q, want a (tracked by id, not index)", got)
	}
}

func TestStackPrevious_NoneYetDoesNothing(t *testing.T) {
	g := newTestGroup(3, 1)
	g.applyStackDirection(msg.DirLast)
	if g.activePane != 1 {
		t.Fatalf("activePane = %d, want unchanged 1", g.activePane)
	}
}

func TestStackPrevious_ClosedOrMovedOutDoesNothing(t *testing.T) {
	g := newTestGroup(3, 0)
	g.stackedPaneSelect(2) // a -> c, previous a
	// a leaves this group (closed, or moved to another stack).
	g.paneRefs = g.paneRefs[1:] // order bc, c at index 1
	g.activePane = 1
	g.applyStackDirection(msg.DirLast)
	if got := activeLetter(g); got != "c" {
		t.Fatalf("active %q, want c (previous gone: nothing happens)", got)
	}
}

func TestStackPrevious_HiddenDoesNothing(t *testing.T) {
	g := newTestGroup(3, 0)
	g.stackedPaneSelect(1) // a -> b
	g.paneRefs[0].hidden = true
	g.applyStackDirection(msg.DirLast)
	if got := activeLetter(g); got != "b" {
		t.Fatalf("active %q, want b (a hidden: nothing happens)", got)
	}
}

func TestStackPrevious_EachStackHasItsOwn(t *testing.T) {
	g1, g2 := newTestGroup(3, 0), newTestGroup(3, 2)
	g1.stackedPaneSelect(1) // g1: a -> b
	g2.stackedPaneSelect(0) // g2: c -> a
	g1.applyStackDirection(msg.DirLast)
	g2.applyStackDirection(msg.DirLast)
	if activeLetter(g1) != "a" || activeLetter(g2) != "c" {
		t.Fatalf("g1 %q g2 %q, want a and c", activeLetter(g1), activeLetter(g2))
	}
}
