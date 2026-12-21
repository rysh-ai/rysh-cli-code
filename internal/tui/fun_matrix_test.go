// SPDX-License-Identifier: Apache-2.0

package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// FUN-MATRIX (founder 2026-12-02 14:50Z): `##rysh fun matrix` flashes random
// green letters in every pane title of the tab, one pane at a time, top to
// bottom, about 1 s each, and ends after the last pane. Display only.

func funMatrixModel() Model {
	tab := domain.TabSnapshot{ID: "t1", Lanes: []domain.LaneSnapshot{
		{ID: "l1", PaneGroups: []domain.PaneGroupSnapshot{{Panes: []domain.PaneSnapshot{
			{ID: "pane-a", Title: "abc-der"}, {ID: "pane-b", Title: "fgh-ijk", GivenName: "builder"}}}}},
		{ID: "l2", PaneGroups: []domain.PaneGroupSnapshot{{Panes: []domain.PaneSnapshot{
			{ID: "pane-c", Title: "lmn-opq"}}}}},
	}}
	return Model{snapshot: domain.WorkspaceSnapshot{Tabs: []domain.TabSnapshot{tab}, ActiveTabID: "t1", ActivePaneID: "pane-a"}}
}

func TestFunMatrixCommand(t *testing.T) {
	for _, c := range []struct {
		text, mode string
		want       bool
	}{
		{"##rysh fun matrix", "shell", true},
		{"  ##rysh fun matrix  ", "prompt", true},
		{"rysh fun matrix", "rysh", true},
		{"rysh fun matrix", "shell", false},
		{"##rysh fun", "shell", false},
		{"##rysh fun rain", "shell", false},
		{"##rysh status", "shell", false},
	} {
		if got := isFunMatrixCommand(c.text, c.mode); got != c.want {
			t.Errorf("isFunMatrixCommand(%q, %q) = %v, want %v", c.text, c.mode, got, c.want)
		}
	}
}

// Every lane runs at once, each walking its own panes top to bottom,
// funMatrixFrames ticks a pane; the run ends when the longest lane ends
// (founder 15:19Z: lanes in parallel, and every lane, not only 1 and 2).
func TestFunMatrixRunsEveryLaneInParallel(t *testing.T) {
	m := funMatrixModel()
	l3 := domain.LaneSnapshot{ID: "l3", PaneGroups: []domain.PaneGroupSnapshot{{Panes: []domain.PaneSnapshot{{ID: "pane-d"}}}}}
	l4 := domain.LaneSnapshot{ID: "l4", Collapsed: true, PaneGroups: []domain.PaneGroupSnapshot{{Panes: []domain.PaneSnapshot{{ID: "pane-e"}, {ID: "pane-f"}}}}}
	m.snapshot.Tabs[0].Lanes = append(m.snapshot.Tabs[0].Lanes, l3, l4)
	if m.toggleFunMatrix() == nil {
		t.Fatalf("start: want a tick command")
	}
	run := m.fun.run
	lit := func() (ids []string) {
		for _, id := range []string{"pane-a", "pane-b", "pane-c", "pane-d", "pane-e", "pane-f"} {
			if m.funMatrixOn(id) {
				ids = append(ids, id)
			}
		}
		return ids
	}
	want := map[int]string{
		0:                   "pane-a pane-c pane-d pane-e",
		funMatrixFrames - 1: "pane-a pane-c pane-d pane-e",
		funMatrixFrames:     "pane-b pane-f",
	}
	for tick := 0; tick < 2*funMatrixFrames; tick++ {
		if w, ok := want[tick]; ok {
			if got := strings.Join(lit(), " "); got != w {
				t.Fatalf("tick %d: lit %q, want %q", tick, got, w)
			}
		}
		if _, ok := m.funMatrixLaneLit("l4"); !ok {
			t.Fatalf("tick %d: folded lane l4 not lit while it has panes to walk", tick)
		}
		if _, ok := m.funMatrixLaneLit("l3"); ok != (tick < funMatrixFrames) {
			t.Fatalf("tick %d: lane l3 lit = %v", tick, ok)
		}
		updated, cmd := m.Update(funMatrixTickMsg{run: run})
		m = updated.(Model)
		if last := tick == 2*funMatrixFrames-1; (cmd == nil) != last {
			t.Fatalf("tick %d: re-armed = %v, want %v", tick, cmd != nil, !last)
		}
	}
	if got := lit(); len(got) != 0 {
		t.Fatalf("after the longest lane: still lit %v", got)
	}
	if funMatrixStep*funMatrixFrames < 800e6 || funMatrixStep*funMatrixFrames > 1200e6 {
		t.Fatalf("time per pane %v, want about 1 s", funMatrixStep*funMatrixFrames)
	}
}

// Any key stops it, and so does a second run; a tick of a stopped run does
// nothing.
func TestFunMatrixStopsOnKeyOrSecondRun(t *testing.T) {
	m := funMatrixModel()
	m.toggleFunMatrix()
	if !m.funMatrixOn("pane-a") {
		t.Fatalf("start: pane-a not lit")
	}
	run := m.fun.run
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	m = updated.(Model)
	if m.funMatrixOn("pane-a") {
		t.Fatalf("a key must stop the matrix")
	}
	if _, cmd := m.Update(funMatrixTickMsg{run: run}); cmd != nil {
		t.Fatalf("a stale tick re-armed")
	}
	m.toggleFunMatrix()
	if !m.funMatrixOn("pane-a") {
		t.Fatalf("restart: pane-a not lit")
	}
	if m.toggleFunMatrix() != nil || m.funMatrixOn("pane-a") {
		t.Fatalf("a second run must stop it")
	}
}

func withColor(t *testing.T) {
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.ANSI256)
	t.Cleanup(func() { lipgloss.SetColorProfile(prev) })
}

const green = "38;5;42m"

// The lit pane's title shows some letters green; its text is unchanged; the
// other titles carry no green.
func TestFunMatrixPaintsOnlyTheLitTitle(t *testing.T) {
	withColor(t)
	m := funMatrixModel()
	m.toggleFunMatrix()
	panes := m.activeTab().FlatPanes()
	m.fun.tick = funMatrixFrames // pane-b (lane 1, collapsed) is lit
	lit, other := panes[1], panes[0]
	other.StackCollapsed = true
	plain := ansi.Strip(m.renderCollapsedStackPane(lit, 100))
	seen := map[string]bool{}
	for f := 0; f < funMatrixFrames; f++ {
		m.fun.tick = funMatrixFrames + f
		line := m.renderCollapsedStackPane(lit, 100)
		if !strings.Contains(line, green) {
			t.Fatalf("frame %d: lit collapsed title has no green letter: %q", f, line)
		}
		if got := ansi.Strip(line); got != plain {
			t.Fatalf("frame %d: text changed %q, want %q", f, got, plain)
		}
		seen[line] = true
		if o := m.renderCollapsedStackPane(other, 100); strings.Contains(o, green) {
			t.Fatalf("frame %d: unlit title painted: %q", f, o)
		}
	}
	if len(seen) < 3 {
		t.Fatalf("letters do not change between frames (%d distinct)", len(seen))
	}

	// The expanded (bordered) title, also when the border cuts it short.
	m.fun.tick = 0 // pane-a and pane-c are lit
	a := panes[0]
	title := m.paneBorderTitle(a)
	for _, width := range []int{80, 14} {
		box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Width(width).Render("x")
		line := injectBorderTitle(box, title, true, lipgloss.Color("63"), width)
		got := m.paintFunMatrix(line, title, a, borderTitleStyle(true))
		if !strings.Contains(got, green) {
			t.Fatalf("width %d: expanded lit title has no green: %q", width, got)
		}
		if ansi.Strip(got) != ansi.Strip(line) {
			t.Fatalf("width %d: text changed %q, want %q", width, ansi.Strip(got), ansi.Strip(line))
		}
		if o := m.paintFunMatrix(line, title, panes[1], borderTitleStyle(true)); o != line {
			t.Fatalf("width %d: unlit pane painted", width)
		}
	}
}

// A folded lane draws no pane titles, so its strip label flashes instead.
func TestFunMatrixLightsAFoldedLaneStrip(t *testing.T) {
	withColor(t)
	m := funMatrixModel()
	m.snapshot.Tabs[0].Lanes[1].Name = "builders"
	m.toggleFunMatrix()
	lane := m.activeTab().FlatLanes()[1]
	plain := ansi.Strip(m.renderCollapsedLane(lane, 1, 12))
	lane1 := m.activeTab().FlatLanes()[0]
	for tick := 0; tick < funMatrixFrames; tick++ {
		m.fun.tick = tick
		got := m.renderCollapsedLane(lane, 1, 12)
		if !strings.Contains(got, green) {
			t.Fatalf("tick %d: folded lane strip has no green: %q", tick, got)
		}
		if ansi.Strip(got) != plain {
			t.Fatalf("tick %d: strip text changed", tick)
		}
	}
	m.fun.tick = funMatrixFrames // lane 2 has one pane: done
	if got := m.renderCollapsedLane(lane, 1, 12); strings.Contains(got, green) {
		t.Fatalf("finished lane strip still green")
	}
	if got := m.renderCollapsedLane(lane1, 0, 12); !strings.Contains(got, green) {
		t.Fatalf("lane 1 (two panes) strip not green at tick %d", m.fun.tick)
	}
}
