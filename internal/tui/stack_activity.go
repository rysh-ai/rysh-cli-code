// SPDX-License-Identifier: Apache-2.0

package tui

import (
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// TUI-ACT (sprint 0.2.22, founder feature request): a COLLAPSED stacked pane
// shows that it is printing by walking one capital letter through the system
// name segment of its title (Abc-der, aBc-der … abc-deR, skipping '-' and the
// '.' padding). A user-given name, shown in its own segment, is never touched:
// nearly every pane the founder runs is a named claude worker, so leaving those
// out animated nothing he could see (founder 11-22 23:19Z). Display only: the
// pane's real name (@name, tab-msg, ##pane name) never changes. One shared ticker runs only while some collapsed pane in
// the active tab printed in the last activityWindow; it stops by itself.
const (
	activityWindow = 2 * time.Second
	activityStep   = 200 * time.Millisecond
)

// activityLetterColor paints the moving capital (founder 11-23 01:01Z); lipgloss
// drops it on a no-colour terminal like every other title colour.
var activityLetterColor = lipgloss.Color("42")

// activityTickMsg advances every animated name by one letter.
type activityTickMsg struct{}

func activityTickCmd() tea.Cmd {
	return tea.Tick(activityStep, func(time.Time) tea.Msg { return activityTickMsg{} })
}

// activityName returns name with the letter at step frame upper-cased,
// counting only runes other than '-' and the '.' padding, and looping. A name
// with no letters is returned unchanged.
func activityName(name string, frame int) string {
	i := activityLetter(name, frame)
	if i < 0 {
		return name
	}
	r := []rune(name)
	r[i] = unicode.ToUpper(r[i])
	return string(r)
}

// activityLetter returns the rune index activityName upper-cases at frame, or
// -1 when name has no letters.
func activityLetter(name string, frame int) int {
	var letters []int
	for i, c := range []rune(name) {
		if c != '-' && c != '.' {
			letters = append(letters, i)
		}
	}
	if len(letters) == 0 {
		return -1
	}
	return letters[((frame%len(letters))+len(letters))%len(letters)]
}

// paneShowsActivity reports whether pane's title line animates now: collapsed,
// not focused, and output within activityWindow.
func (m Model) paneShowsActivity(pane domain.PaneSnapshot, now time.Time) bool {
	if !pane.StackCollapsed || pane.ID == m.snapshot.ActivePaneID {
		return false
	}
	last, ok := m.paneLastOutput[pane.ID]
	return ok && now.Sub(last) < activityWindow
}

// anyPaneShowsActivity reports whether some pane of the active tab animates.
func (m Model) anyPaneShowsActivity(now time.Time) bool {
	tab := m.activeTab()
	if tab == nil {
		return false
	}
	for _, p := range tab.FlatPanes() {
		if m.paneShowsActivity(p, now) {
			return true
		}
	}
	return false
}

// noteOutput records that the given panes printed at now. It returns true when
// the shared ticker must start (it was not running and a collapsed pane now
// animates); the caller then schedules activityTickCmd.
func (m *Model) noteOutput(paneIDs []string, now time.Time) bool {
	if m.paneLastOutput == nil {
		m.paneLastOutput = make(map[string]time.Time)
	}
	for _, id := range paneIDs {
		if id != "" {
			m.paneLastOutput[id] = now
		}
	}
	if m.actTicking || !m.anyPaneShowsActivity(now) {
		return false
	}
	m.actTicking = true
	return true
}

// activityTick advances the animation one step. It returns true to re-arm the
// ticker; false stops it (nothing printed for activityWindow), after dropping
// the stale output times.
func (m *Model) activityTick(now time.Time) bool {
	if m.anyPaneShowsActivity(now) {
		m.actFrame++
		return true
	}
	m.actTicking = false
	for id, last := range m.paneLastOutput {
		if now.Sub(last) >= activityWindow {
			delete(m.paneLastOutput, id)
		}
	}
	return false
}
