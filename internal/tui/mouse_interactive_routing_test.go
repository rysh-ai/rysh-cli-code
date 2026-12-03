// SPDX-License-Identifier: Apache-2.0

package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/rysh-ai/rysh-cli-code/internal/bus"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	msgpkg "github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// TestDragCopyOnActivePane drives the full press->motion->release flow on the
// ACTIVE pane in normal mode (so no focus NATS message is sent) and checks that
// a copy was attempted (flashMsg set) with the expected selected text. This is
// the regression guard for normal-mode mouse copy.
func TestDragCopyOnActivePane(t *testing.T) {
	output := "line0aaaa\nline1bbbb\nline2cccc\nline3dddd"
	m := buildTestModel(120, 30, output)
	r := m.paneRects[0]

	press := tea.MouseMsg{X: r.x + 0, Y: r.y + 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress}
	mm, _ := m.handleMouse(press)
	m = mm.(Model)

	motion := tea.MouseMsg{X: r.x + 4, Y: r.y + 2, Button: tea.MouseButtonLeft, Action: tea.MouseActionMotion}
	mm, _ = m.handleMouse(motion)
	m = mm.(Model)

	release := tea.MouseMsg{X: r.x + 4, Y: r.y + 2, Button: tea.MouseButtonLeft, Action: tea.MouseActionRelease}
	mm, _ = m.handleMouse(release)
	m = mm.(Model)

	if !m.selection.active {
		t.Errorf("selection not active after drag")
	}
	if m.flashMsg == "" {
		t.Errorf("flashMsg empty: copy was not attempted (extract returned empty?)")
	}
	got := m.extractSelectedText()
	if !strings.Contains(got, "line0") {
		t.Errorf("expected selected text to include the first content row, got %q", got)
	}
}

// buildInteractiveMultiModel builds a TWO-lane model (side-by-side panes). The
// active pane (pane-a) is an interactive program with mouse tracking on
// (RawMode + MouseEnabled), and the TUI is in modeRaw. pane-b is a normal pane.
func buildInteractiveMultiModel(b *bus.Bus) Model {
	var pub *msgpkg.NATSPublisher
	if b != nil {
		pub = b.Publisher()
	}
	pa := domain.PaneSnapshot{ID: "pane-a", Title: "claude", Status: "running", ProviderName: "claude", Flex: 1, RawMode: true, MouseEnabled: true}
	pb := domain.PaneSnapshot{ID: "pane-b", Title: "shell", Status: "ready", ProviderName: "shell", Flex: 1, Output: "hello world from pane b"}
	tab := domain.TabSnapshot{
		ID:           "tab-1",
		Title:        "t1",
		ActivePaneID: "pane-a",
		Lanes: []domain.LaneSnapshot{
			{ID: "lane-a", Flex: 1, ActivePaneID: "pane-a", PaneGroups: []domain.PaneGroupSnapshot{{ID: "g-a", RowFlex: 1, ActivePaneID: "pane-a", Panes: []domain.PaneSnapshot{pa}}}},
			{ID: "lane-b", Flex: 1, ActivePaneID: "pane-b", PaneGroups: []domain.PaneGroupSnapshot{{ID: "g-b", RowFlex: 1, ActivePaneID: "pane-b", Panes: []domain.PaneSnapshot{pb}}}},
		},
	}
	m := Model{
		snapshot:          domain.WorkspaceSnapshot{Tabs: []domain.TabSnapshot{tab}, ActiveTabID: "tab-1", ActivePaneID: "pane-a"},
		mode:              modeRaw,
		width:             120,
		height:            40,
		inputs:            map[string]textinput.Model{},
		paneInputModes:    map[string]string{},
		panePastedText:    map[string]string{},
		paneHistoryIdx:    map[string]int{},
		paneHistorySaved:  map[string]string{},
		paneScrollOffsets: map[string]int{},
		pipelineOutputs:   map[string]string{},
		attentionState:    map[string]*attentionInfo{},
		pub:               pub,
		bus:               b,
		workspaceInbox:    msgpkg.T("ws", "inbox"),
	}
	m.recomputePaneRects()
	return m
}

// TestInteractivePaneClickFocusesOtherPane is the regression test for the fix:
// when the active pane is an interactive program with mouse tracking on, a
// left-click on a DIFFERENT pane must be handled by the multiplexer (focus /
// selection), NOT swallowed by the active pane's PTY. Before the fix, the
// MouseMsg routing forwarded every event to forwardRawMouse, which silently
// dropped clicks outside the active pane.
func TestInteractivePaneClickFocusesOtherPane(t *testing.T) {
	b := startTestBus(t)
	m := buildInteractiveMultiModel(b)

	// Locate pane-b's rect (the non-active pane).
	var rb *paneRect
	for i := range m.paneRects {
		if m.paneRects[i].paneID == "pane-b" {
			rb = &m.paneRects[i]
		}
	}
	if rb == nil {
		t.Fatalf("pane-b rect not found; rects=%+v", m.paneRects)
	}

	// Left-press inside pane-b while pane-a (interactive) is active and modeRaw.
	press := tea.MouseMsg{X: rb.x + 1, Y: rb.y + 1, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress}
	updated, _ := m.Update(press)
	got := updated.(Model)

	// handleMouse ran (not forwardRawMouse): it records a selection anchored on
	// pane-b and starts dragging. forwardRawMouse never touches m.selection.
	if got.selection.paneID != "pane-b" {
		t.Fatalf("click on non-active pane was not routed to the multiplexer: selection.paneID=%q (want pane-b)", got.selection.paneID)
	}
	if !got.selection.dragging {
		t.Errorf("expected selection.dragging=true after press on pane-b")
	}
}

// paneARect returns pane-a's content rect in buildInteractiveMultiModel.
func paneARect(t *testing.T, m Model) paneRect {
	t.Helper()
	for _, r := range m.paneRects {
		if r.paneID == "pane-a" {
			return r
		}
	}
	t.Fatalf("pane-a rect not found")
	return paneRect{}
}

// rawInputCount subscribes to pane-a's raw input subject and returns a func
// that reports how many messages (bytes sent to the program) arrived.
func rawInputCount(t *testing.T, b *bus.Bus) func() int {
	t.Helper()
	sub, err := b.Conn().SubscribeSync(msgpkg.T("pane", "pane-a", "rawinput"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	return func() int {
		_ = b.Conn().Flush()
		n := 0
		for {
			if _, err := sub.NextMsg(200 * time.Millisecond); err != nil {
				return n
			}
			n++
		}
	}
}

// TestInteractivePaneClickOnSelfForwardsToPTY guards the click half: a click
// (press + release on the same cell) INSIDE the active interactive pane still
// reaches its program as a press and a release, and starts no selection. The
// press is held until the release shows it was not a drag.
func TestInteractivePaneClickOnSelfForwardsToPTY(t *testing.T) {
	b := startTestBus(t)
	m := buildInteractiveMultiModel(b)
	count := rawInputCount(t, b)
	ra := paneARect(t, m)

	press := tea.MouseMsg{X: ra.x + 1, Y: ra.y + 1, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress}
	updated, _ := m.Update(press)
	release := tea.MouseMsg{X: ra.x + 1, Y: ra.y + 1, Button: tea.MouseButtonLeft, Action: tea.MouseActionRelease}
	updated, _ = updated.(Model).Update(release)
	got := updated.(Model)

	if got.selection.active || got.selection.dragging {
		t.Errorf("a click must not leave a selection: %+v", got.selection)
	}
	if n := count(); n != 2 {
		t.Errorf("program got %d mouse messages for a click, want 2 (press + release)", n)
	}
}

// TestInteractivePaneDragCopiesScreen is the regression test for copying from
// a claude pane: claude turns mouse tracking on, and every drag used to go to
// claude, so nothing was ever copied. A left drag inside the active
// interactive pane must now select and copy the VT screen text it shows, and
// send nothing to the program.
func TestInteractivePaneDragCopiesScreen(t *testing.T) {
	var copied []string
	prev := writeClipboard
	writeClipboard = func(s string) error { copied = append(copied, s); return nil }
	t.Cleanup(func() { writeClipboard = prev })

	b := startTestBus(t)
	m := buildInteractiveMultiModel(b)
	tab := &m.snapshot.Tabs[0]
	tab.Lanes[0].PaneGroups[0].Panes[0].VTScreen = []string{
		"\x1b[1mhello from claude\x1b[0m",
		"second line here",
	}
	m.recomputePaneRects()
	count := rawInputCount(t, b)
	ra := paneARect(t, m)

	// Row 0 of the rect is the meta line; VT row 0 is rect row 1.
	steps := []tea.MouseMsg{
		{X: ra.x + 0, Y: ra.y + 1, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress},
		{X: ra.x + 5, Y: ra.y + 2, Button: tea.MouseButtonLeft, Action: tea.MouseActionMotion},
		{X: ra.x + 5, Y: ra.y + 2, Button: tea.MouseButtonLeft, Action: tea.MouseActionRelease},
	}
	var model tea.Model = m
	for _, s := range steps {
		model, _ = model.(Model).Update(s)
	}

	want := "hello from claude\nsecond"
	if len(copied) != 1 || copied[0] != want {
		t.Fatalf("copied %q, want [%q]", copied, want)
	}
	if n := count(); n != 0 {
		t.Errorf("a drag sent %d mouse messages to the program, want 0", n)
	}
	// The highlight is drawn over the same rows.
	view := model.(Model).View()
	if !strings.Contains(view, "hello from claude") {
		t.Errorf("view lost the selected text while highlighted")
	}
}

// TestInteractivePaneAltDragForwards keeps an escape hatch for programs that
// use drags themselves (vim visual mode): Alt+drag goes to the program.
func TestInteractivePaneAltDragForwards(t *testing.T) {
	b := startTestBus(t)
	m := buildInteractiveMultiModel(b)
	count := rawInputCount(t, b)
	ra := paneARect(t, m)

	var model tea.Model = m
	for _, s := range []tea.MouseMsg{
		{X: ra.x + 1, Y: ra.y + 1, Alt: true, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress},
		{X: ra.x + 4, Y: ra.y + 2, Alt: true, Button: tea.MouseButtonLeft, Action: tea.MouseActionMotion},
		{X: ra.x + 4, Y: ra.y + 2, Alt: true, Button: tea.MouseButtonLeft, Action: tea.MouseActionRelease},
	} {
		model, _ = model.(Model).Update(s)
	}
	if sel := model.(Model).selection; sel.active || sel.dragging {
		t.Errorf("Alt+drag started a rysh selection: %+v", sel)
	}
	if n := count(); n != 3 {
		t.Errorf("Alt+drag sent %d mouse messages to the program, want 3", n)
	}
}
