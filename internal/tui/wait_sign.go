// SPDX-License-Identifier: Apache-2.0

package tui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// WAIT-SH (design 123, founder 2026-12-01/02): while a pane's claude waits,
// the title's mode segment ("Shell") shows what it waits on, from the wait.*
// keys the daemon reads off the pane's claude transcript:
//
//	| / 4m      a foreground shell command: revolving bar + minutes so far,
//	            or "~Nm" left when past runs of the same command give an ETA
//	? Ask 3m    a question or plan approval, yellow, blinking
//	! Allow 3m  a permission prompt, red, blinking
//	? Reply     the turn ended with a plain-text question, yellow
//
// and the message arrows ">L1-17+2" (sent to lane 1 pane 17, and 2 more) and
// "<L2-4" (from lane 2 pane 4). Plain characters, no emoji.

// waitStep is one revolving-bar step; a blinking sign is on every other step.
const waitStep = 500 * time.Millisecond

var (
	waitShellColor = lipgloss.Color("42")
	waitAskColor   = lipgloss.Color("220")
	waitAllowColor = lipgloss.Color("196")
)

var waitBar = []string{`|`, `/`, `-`, `\`}

// waitTickMsg advances the revolving bar and the blink.
type waitTickMsg struct{}

func waitTickCmd() tea.Cmd {
	return tea.Tick(waitStep, func(time.Time) tea.Msg { return waitTickMsg{} })
}

func (m Model) waitClock() time.Time {
	if m.waitNow != nil {
		return m.waitNow()
	}
	return time.Now()
}

// waitTitleLabel returns the title segment that replaces the mode label while
// the pane's claude waits (design 123), its colour and whether it blinks; ok is
// false when the pane shows no sign.
func waitTitleLabel(meta map[string]string, now time.Time, frame int) (label string, color lipgloss.Color, blink, ok bool) {
	ms, err := strconv.ParseInt(meta[domain.PaneMetaWaitSince], 10, 64)
	if err != nil {
		ms = now.UnixMilli()
	}
	elapsed := max(0, now.Sub(time.UnixMilli(ms)))
	mins := fmt.Sprintf("%dm", int(elapsed/time.Minute))
	switch meta[domain.PaneMetaWaitSign] {
	case "shell":
		bar := waitBar[((frame%len(waitBar))+len(waitBar))%len(waitBar)]
		if eta, err := strconv.ParseInt(meta[domain.PaneMetaWaitETA], 10, 64); err == nil && eta > 0 {
			if left := time.Duration(eta)*time.Millisecond - elapsed; left > 0 {
				return fmt.Sprintf("%s ~%dm", bar, int((left+time.Minute-1)/time.Minute)), waitShellColor, false, true
			}
		}
		return bar + " " + mins, waitShellColor, false, true
	case "ask":
		return "? Ask " + mins, waitAskColor, true, true
	case "allow":
		return "! Allow " + mins, waitAllowColor, true, true
	case "reply":
		return "? Reply", waitAskColor, false, true
	}
	return "", "", false, false
}

// paneWaitLabel is the pane's wait sign at the model's clock and step.
func (m Model) paneWaitLabel(pane domain.PaneSnapshot) (label string, color lipgloss.Color, blink, ok bool) {
	return waitTitleLabel(pane.Meta, m.waitClock(), m.waitFrame)
}

// paneArrowLabel returns the pane's message arrows, e.g. ">L1-17+2 <L2-4", or
// "" when rysh can place none of the panes in this workspace.
func (m Model) paneArrowLabel(pane domain.PaneSnapshot) string {
	// The newest pane rysh can place, plus how many others there are.
	one := func(dir, key string) string {
		refs := strings.Split(pane.Meta[key], ",")
		for _, ref := range refs {
			if at := m.panePlace(ref); at != "" {
				if len(refs) > 1 {
					return fmt.Sprintf("%s%s+%d", dir, at, len(refs)-1)
				}
				return dir + at
			}
		}
		return ""
	}
	var parts []string
	for _, s := range []string{one(">", domain.PaneMetaWaitTo), one("<", domain.PaneMetaWaitFrom)} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " ")
}

// panePlace returns "L<lane>-<pane>" for "@name" (the given name) or a pane
// id prefix: the lane's place in its tab and the pane's [N/M] number. The
// number comes from the drawn panes (FlatLanes), as the title's does: the
// snapshot's own panes carry no stack position.
func (m Model) panePlace(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	name, isName := strings.CutPrefix(ref, "@")
	for _, tab := range m.snapshot.Tabs {
		for li, lane := range tab.FlatLanes() {
			for _, p := range lane.VisiblePanes {
				if isName && p.GivenName == name || !isName && len(ref) >= 8 && strings.HasPrefix(p.ID, ref) {
					return fmt.Sprintf("L%d-%d", li+1, p.StackPosition+1)
				}
			}
		}
	}
	return ""
}

// paintWaitSign colours the wait sign inside a rendered title line whose
// title text was drawn with base. Off on a blinking sign's dark step, and a
// no-op on a terminal without colour.
func (m Model) paintWaitSign(line string, pane domain.PaneSnapshot, base lipgloss.Style) string {
	label, color, blink, ok := m.paneWaitLabel(pane)
	if !ok || blink && m.waitFrame%2 == 1 {
		return line
	}
	seg := "| " + label
	i := strings.Index(line, seg)
	if i < 0 {
		return line
	}
	i += 2
	painted := lipgloss.NewStyle().Foreground(color).Bold(true).Render(label)
	if painted == label {
		return line
	}
	open := base.Render("\x00")
	if j := strings.Index(open, "\x00"); j >= 0 {
		open = open[:j]
	} else {
		open = ""
	}
	return line[:i] + "\x1b[0m" + painted + open + line[i+len(label):]
}

// anyPaneWaits reports whether a pane of the active tab shows a moving sign.
func (m Model) anyPaneWaits() bool {
	tab := m.activeTab()
	if tab == nil {
		return false
	}
	for _, p := range tab.FlatPanes() {
		if s := p.Meta[domain.PaneMetaWaitSign]; s == "shell" || s == "ask" || s == "allow" {
			return true
		}
	}
	return false
}

// waitTickStart starts the ticker when a sign moves and it is not running.
func (m *Model) waitTickStart() tea.Cmd {
	if m.waitTicking || !m.anyPaneWaits() {
		return nil
	}
	m.waitTicking = true
	return waitTickCmd()
}

// waitTick advances one step; false stops the ticker (nothing moves).
func (m *Model) waitTick() bool {
	if !m.anyPaneWaits() {
		m.waitTicking = false
		return false
	}
	m.waitFrame++
	return true
}
