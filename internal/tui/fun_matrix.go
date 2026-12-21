// SPDX-License-Identifier: Apache-2.0

package tui

import (
	"math/rand"
	"strings"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// FUN-MATRIX (founder 2026-12-02 14:50Z, parallel lanes 15:19Z): `##rysh fun
// matrix` lights the pane titles of the active tab. Every lane runs at the same
// time, each walking its own panes top to bottom (stacked title rows included),
// flashing random letters green for about a second a pane; a folded lane
// flashes its strip label for as long as its panes would take. The run ends
// when the longest lane ends. Display only: nothing reaches the daemon or a
// PTY, and no state changes. Any key, or a second run, stops it. The TUI
// carries it out itself, like `##rysh restart` (rysh_restart.go), so a terminal
// attached to an older daemon has it too.
const (
	funMatrixStep   = 80 * time.Millisecond
	funMatrixFrames = 12 // ticks per pane: about 1 s
)

// funMatrixColor is the TUI-ACT green; lipgloss drops it on a no-colour
// terminal, and then nothing is painted.
var funMatrixColor = activityLetterColor

// funMatrixTickMsg advances run by one frame; a tick of an older run is dropped.
type funMatrixTickMsg struct{ run int }

func funMatrixTickCmd(run int) tea.Cmd {
	return tea.Tick(funMatrixStep, func(time.Time) tea.Msg { return funMatrixTickMsg{run: run} })
}

// funMatrix is the running matrix: each lane's pane ids in draw order, and the
// frame count since the start. lanes is nil when it is not running; run counts
// the starts.
type funMatrix struct {
	run   int
	lanes []funMatrixLane
	tick  int
}

type funMatrixLane struct {
	id    string
	panes []string
}

// isFunMatrixCommand reports whether a submitted line is `##rysh fun matrix`.
// In rysh mode the "##" is implied, as for `##rysh restart`.
func isFunMatrixCommand(text, mode string) bool {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "##") {
		text = strings.TrimPrefix(text, "##")
	} else if mode != "rysh" {
		return false
	}
	f := strings.Fields(text)
	return len(f) == 3 && f[0] == "rysh" && f[1] == "fun" && f[2] == "matrix"
}

// toggleFunMatrix starts the matrix over every lane of the active tab, or stops
// a running one. It returns the first tick, or nil.
func (m *Model) toggleFunMatrix() tea.Cmd {
	if m.fun.lanes != nil {
		m.stopFunMatrix()
		return nil
	}
	tab := m.activeTab()
	if tab == nil {
		return nil
	}
	var lanes []funMatrixLane
	for _, l := range tab.FlatLanes() {
		fl := funMatrixLane{id: l.LaneID}
		for _, p := range l.VisiblePanes {
			fl.panes = append(fl.panes, p.ID)
		}
		if len(fl.panes) > 0 {
			lanes = append(lanes, fl)
		}
	}
	if len(lanes) == 0 {
		return nil
	}
	m.fun = funMatrix{run: m.fun.run + 1, lanes: lanes}
	return funMatrixTickCmd(m.fun.run)
}

// stopFunMatrix ends the matrix; every title is plain on the next frame.
func (m *Model) stopFunMatrix() { m.fun = funMatrix{run: m.fun.run} }

// funMatrixTick advances run one frame. It returns true to re-arm the ticker;
// false once the longest lane has walked all its panes.
func (m *Model) funMatrixTick(run int) bool {
	if m.fun.lanes == nil || run != m.fun.run {
		return false
	}
	m.fun.tick++
	for _, l := range m.fun.lanes {
		if m.fun.tick < len(l.panes)*funMatrixFrames {
			return true
		}
	}
	m.stopFunMatrix()
	return false
}

// funMatrixLit reports whether pane id is lit now, and a number that differs
// per lit pane and per frame (it seeds the letters).
func (m Model) funMatrixLit(id string) (int64, bool) {
	k := m.fun.tick / funMatrixFrames
	for i, l := range m.fun.lanes {
		if id != "" && k < len(l.panes) && l.panes[k] == id {
			return int64(m.fun.run)<<40 | int64(i)<<24 | int64(m.fun.tick), true
		}
	}
	return 0, false
}

// funMatrixLaneLit is funMatrixLit for a folded lane's strip: lit while the
// lane still has panes to walk.
func (m Model) funMatrixLaneLit(laneID string) (int64, bool) {
	for i, l := range m.fun.lanes {
		if l.id == laneID && m.fun.tick < len(l.panes)*funMatrixFrames {
			return int64(m.fun.run)<<40 | int64(i)<<24 | int64(m.fun.tick), true
		}
	}
	return 0, false
}

// paintFunMatrix paints random letters of pane's title green in a rendered
// title line, when pane is the lit one. title is the plain text the line
// shows; a border that cut it short shows only a prefix, so the longest shown
// prefix is painted (and a wait sign painted inside it ends the prefix).
func (m Model) paintFunMatrix(line, title string, pane domain.PaneSnapshot, base lipgloss.Style) string {
	seed, ok := m.funMatrixLit(pane.ID)
	if !ok {
		return line
	}
	green := lipgloss.NewStyle().Foreground(funMatrixColor)
	if green.Render("x") == "x" {
		return line
	}
	top := line // only the title line: a short prefix must not match pane text
	if nl := strings.IndexByte(line, '\n'); nl >= 0 {
		top = line[:nl]
	}
	r := []rune(title)
	for n := len(r); n >= min(3, len(r)) && n > 0; n-- {
		seg := string(r[:n])
		i := strings.Index(top, seg)
		if i < 0 {
			continue
		}
		open := base.Render("\x00")
		if j := strings.Index(open, "\x00"); j >= 0 {
			open = open[:j]
		} else {
			open = ""
		}
		rng := rand.New(rand.NewSource(seed))
		lit := funMatrixLetters([]rune(seg), rng)
		var b strings.Builder
		for k, c := range []rune(seg) {
			if lit[k] {
				b.WriteString("\x1b[0m" + green.Render(string(c)) + open)
			} else {
				b.WriteRune(c)
			}
		}
		return line[:i] + b.String() + line[i+len(seg):]
	}
	return line
}

// funMatrixLetters picks the letters and digits of seg to light: each with
// chance 2 in 5, and at least one.
func funMatrixLetters(seg []rune, rng *rand.Rand) []bool {
	lit := make([]bool, len(seg))
	var cand []int
	for k, c := range seg {
		if unicode.IsLetter(c) || unicode.IsDigit(c) {
			cand = append(cand, k)
			lit[k] = rng.Intn(5) < 2
		}
	}
	for _, k := range cand {
		if lit[k] {
			return lit
		}
	}
	if len(cand) > 0 {
		lit[cand[rng.Intn(len(cand))]] = true
	}
	return lit
}

// funMatrixOn reports whether pane id is lit now.
func (m Model) funMatrixOn(id string) bool {
	_, ok := m.funMatrixLit(id)
	return ok
}

// funMatrixStrip picks the cells of a folded lane's strip label to light, one
// rune per row; none when the lane is not lit.
func (m Model) funMatrixStrip(rows []string, laneID string) []bool {
	lit := make([]bool, len(rows))
	seed, ok := m.funMatrixLaneLit(laneID)
	if !ok {
		return lit
	}
	var seg []rune
	for _, r := range rows {
		seg = append(seg, []rune(r + " ")[0])
	}
	return funMatrixLetters(seg, rand.New(rand.NewSource(seed)))
}
