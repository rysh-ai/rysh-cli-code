// SPDX-License-Identifier: Apache-2.0

package tui

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	msgpkg "github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// TUI-PREV: 's' in stack mode asks for the previously active pane of the stack
// (MsgStackedPaneRotate{DirLast}) and stays in stack mode, like the digits.
func TestStackModeSJumpsToPreviousPane(t *testing.T) {
	b := startTestBus(t)
	nc, codecs := b.Conn(), b.Codecs()
	sub, err := nc.SubscribeSync(msgpkg.T("ws", "inbox"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := nc.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	m := buildStackedRawModel(b)
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	m = updated.(Model)
	if m.mode != modeStack {
		t.Fatalf("after s: expected to stay in modeStack, got %q", m.mode)
	}
	raw, err := sub.NextMsg(time.Second)
	if err != nil {
		t.Fatalf("expected a published message on ws.inbox, got err: %v", err)
	}
	var env msgpkg.NATSEnvelope
	if err := json.Unmarshal(raw.Data, &env); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	decoded, err := codecs.Decode(env.TypeTag, env.Payload)
	if err != nil {
		t.Fatalf("decode %q: %v", env.TypeTag, err)
	}
	rot, ok := decoded.(*msgpkg.MsgStackedPaneRotate)
	if !ok || rot.Direction != msgpkg.DirLast {
		t.Fatalf("expected MsgStackedPaneRotate{DirLast}, got %T %+v", decoded, decoded)
	}
}

// TUI-ACT: while a COLLAPSED stacked pane that carries only its system-given
// name prints (output in the last 2 s), its DISPLAYED name animates one capital
// letter left to right, skipping '-', looping, one step per 200 ms tick. Display
// only: the pane's real name never changes.

func TestActivityNameWalksOneCapitalSkippingDashes(t *testing.T) {
	want := []string{"Abc-der", "aBc-der", "abC-der", "abc-Der", "abc-dEr", "abc-deR", "Abc-der"}
	for frame, w := range want {
		if got := activityName("abc-der", frame); got != w {
			t.Fatalf("frame %d: %q, want %q", frame, got, w)
		}
	}
	if got := activityName("---", 3); got != "---" {
		t.Fatalf("no letters: %q, want unchanged", got)
	}
}

// collapsedModel is buildStackedRawModel with pane-2 collapsed under the given
// system name (and given name, when set).
func collapsedModel(title, given string) (Model, domain.PaneSnapshot) {
	m := buildStackedRawModel(nil)
	p := domain.PaneSnapshot{ID: "pane-2", Title: title, GivenName: given, Status: "ready", ProviderName: "shell", Flex: 1, StackCollapsed: true, StackTotal: 2, StackPosition: 1}
	return m, p
}

func TestCollapsedPaneAnimatesWhilePrinting(t *testing.T) {
	m, p := collapsedModel("abc-der", "")
	now := time.Now()
	m.noteOutput([]string{"pane-2"}, now)
	m.actFrame = 1
	if line := ansi.Strip(m.renderCollapsedStackPane(p, 100)); !strings.Contains(line, "aBc-der") {
		t.Fatalf("printing collapsed pane: %q, want the animated aBc-der", line)
	}
	if p.Title != "abc-der" {
		t.Fatalf("real name changed to %q", p.Title)
	}
}

func TestCollapsedPaneIsPlainWhenQuietOrNamedOrOpen(t *testing.T) {
	// Quiet: the last output is more than 2 s old.
	m, p := collapsedModel("abc-der", "")
	m.noteOutput([]string{"pane-2"}, time.Now().Add(-3*time.Second))
	m.actFrame = 1
	if line := ansi.Strip(m.renderCollapsedStackPane(p, 100)); strings.Contains(line, "aBc-der") || !strings.Contains(line, "abc-der") {
		t.Fatalf("quiet pane: %q, want plain abc-der", line)
	}
	// Focused: the pane that has the focus never animates, even if collapsed.
	m, p = collapsedModel("abc-der", "")
	m.snapshot.ActivePaneID = "pane-2"
	m.noteOutput([]string{"pane-2"}, time.Now())
	m.actFrame = 1
	if line := ansi.Strip(m.renderCollapsedStackPane(p, 100)); strings.Contains(line, "aBc-der") {
		t.Fatalf("focused pane: %q, want no animation", line)
	}
	// Open (not collapsed): the title bar is the normal one.
	m, p = collapsedModel("abc-der", "")
	p.StackCollapsed = false
	m.noteOutput([]string{"pane-2"}, time.Now())
	m.actFrame = 1
	if title := m.paneBorderTitle(p); strings.Contains(title, "aBc-der") {
		t.Fatalf("open pane: %q, want no animation", title)
	}
}

func TestActivityTickerIsSharedAndStopsWhenQuiet(t *testing.T) {
	m, _ := collapsedModel("abc-der", "")
	m.snapshot.Tabs[0].Lanes[0].PaneGroups[0].Panes[1] = domain.PaneSnapshot{ID: "pane-2", Title: "abc-der", StackCollapsed: true, StackTotal: 2, StackPosition: 1}
	now := time.Now()
	if !m.noteOutput([]string{"pane-2"}, now) {
		t.Fatalf("first output on a collapsed pane must start the ticker")
	}
	if m.noteOutput([]string{"pane-2", "pane-1"}, now) {
		t.Fatalf("a second output while ticking must not start another ticker")
	}
	if !m.activityTick(now.Add(200 * time.Millisecond)) {
		t.Fatalf("tick while printing must re-arm")
	}
	if m.actFrame != 1 {
		t.Fatalf("actFrame = %d, want 1 after one tick", m.actFrame)
	}
	if m.activityTick(now.Add(2500 * time.Millisecond)) {
		t.Fatalf("tick after 2 s of quiet must stop the ticker")
	}
	if m.actTicking {
		t.Fatalf("actTicking still set after the ticker stopped")
	}
	if !m.noteOutput([]string{"pane-2"}, now.Add(3*time.Second)) {
		t.Fatalf("new output after a stop must start the ticker again")
	}
}

func TestActivityOutputOnAnOpenPaneStartsNoTicker(t *testing.T) {
	m := buildStackedRawModel(nil) // pane-1 open (its group's active pane), pane-2 collapsed
	if m.noteOutput([]string{"pane-1"}, time.Now()) {
		t.Fatalf("output on the open pane must not start the ticker")
	}
	if !m.noteOutput([]string{"pane-2"}, time.Now()) {
		t.Fatalf("output on the collapsed pane must start the ticker")
	}
}

// TUI-ACT fix (founder 11-22 23:19Z): nearly every pane in the founder's tab
// carries a user-given name (a claude worker), so the first cut, which left
// those alone, animated nothing he could see. The system-name segment walks
// on every collapsed pane; the given name is never touched.
func TestCollapsedNamedPaneAnimatesItsSystemNameOnly(t *testing.T) {
	m, p := collapsedModel("abc-der", "builder")
	m.noteOutput([]string{"pane-2"}, time.Now())
	m.actFrame = 1
	line := ansi.Strip(m.renderCollapsedStackPane(p, 100))
	if !strings.Contains(line, "aBc-der") {
		t.Fatalf("given-name pane: %q, want the system name animated (aBc-der)", line)
	}
	if !strings.Contains(line, "| builder") {
		t.Fatalf("given-name pane: %q, want the given name builder unchanged", line)
	}
	if p.Title != "abc-der" || p.GivenName != "builder" {
		t.Fatalf("real names changed to %q / %q", p.Title, p.GivenName)
	}
}

// The title shows only the first 12 runes of the system name, so the walk
// must run over the shown letters: a capital past the cut is a frame where
// nothing visibly moves. It also skips the '.' padding of a short name.
func TestActivityWalksOnlyTheShownLetters(t *testing.T) {
	m, p := collapsedModel("abcdefghijklmnop", "")
	m.noteOutput([]string{"pane-2"}, time.Now())
	for frame := 0; frame < 16; frame++ {
		m.actFrame = frame
		line := ansi.Strip(m.renderCollapsedStackPane(p, 100))
		shown := "abcdefghijkl"
		if strings.Contains(line, shown) || !strings.ContainsAny(line, "ABCDEFGHIJKL") {
			t.Fatalf("frame %d: %q, want one shown letter upper-cased", frame, line)
		}
	}
	m, p = collapsedModel("abc-der", "")
	m.noteOutput([]string{"pane-2"}, time.Now())
	m.actFrame = 6 // six letters: frame 6 is the first letter again
	if line := ansi.Strip(m.renderCollapsedStackPane(p, 100)); !strings.Contains(line, "Abc-der.....") {
		t.Fatalf("short name frame 6: %q, want Abc-der..... (dots skipped)", line)
	}
}

// End to end through the bus, the path the attached TUI really takes: a
// collapsed claude pane (raw VT, rawDirty) and a collapsed shell pane (plain
// output) both start the animation.
func TestCollapsedPaneAnimatesFromBusSignals(t *testing.T) {
	for _, tc := range []struct {
		name    string
		raw     bool
		publish func(p *msgpkg.NATSPublisher) error
	}{
		{"raw claude pane, rawDirty", true, func(p *msgpkg.NATSPublisher) error { return msgpkg.SendPaneRawDirty(p, "pane-2") }},
		{"plain shell pane, output", false, func(p *msgpkg.NATSPublisher) error {
			return p.Send(msgpkg.T("pane", "pane-2", "output", "shell"), &msgpkg.MsgPaneOutputAppend{Text: "line\n"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := startTestBus(t)
			m := buildStackedRawModel(b)
			g := &m.snapshot.Tabs[0].Lanes[0].PaneGroups[0]
			g.Panes[1] = domain.PaneSnapshot{ID: "pane-2", Title: "abc-der", GivenName: "builder", Status: "running", ProviderName: "claude", Flex: 1, RawMode: tc.raw}
			m.paneContent = map[string]*paneContentBuf{}
			m.visiblePanes = &visiblePaneSet{}
			m.contentCh, m.layoutCh, m.rawDirtyCh, m.vtFrameCh = setupContentSubscriptions(b, m.visiblePanes)
			m.updateVisiblePanes([]string{"pane-1", "pane-2"})
			if err := b.Conn().Flush(); err != nil {
				t.Fatalf("flush: %v", err)
			}
			if err := tc.publish(b.Publisher()); err != nil {
				t.Fatalf("publish: %v", err)
			}
			listen := m.listenContentCmd()
			if tc.raw {
				listen = m.listenRawDirtyCmd()
			}
			got := make(chan tea.Msg, 1)
			go func() { got <- listen() }()
			var signal tea.Msg
			select {
			case signal = <-got:
			case <-time.After(3 * time.Second):
				t.Fatalf("no signal reached the TUI listener")
			}
			updated, _ := m.Update(signal)
			m = updated.(Model)
			if !m.actTicking {
				t.Fatalf("signal %T did not start the activity ticker", signal)
			}
			updated, _ = m.Update(activityTickMsg{})
			m = updated.(Model)
			var p domain.PaneSnapshot
			for _, fp := range m.activeTab().FlatPanes() {
				if fp.ID == "pane-2" {
					p = fp
				}
			}
			if line := ansi.Strip(m.renderCollapsedStackPane(p, 100)); !strings.Contains(line, "aBc-der") {
				t.Fatalf("after %T + one tick: %q, want aBc-der", signal, line)
			}
		})
	}
}

// TUI-ACT follow-up (founder 11-23 01:01Z): the moving capital renders green;
// the rest of the title keeps its grey, and a quiet pane carries no green.
func TestActivityLetterIsGreen(t *testing.T) {
	green := lipgloss.NewStyle().Foreground(activityLetterColor).Render("B")
	m, p := collapsedModel("abc-der", "builder")
	m.noteOutput([]string{"pane-2"}, time.Now())
	m.actFrame = 1
	line := m.renderCollapsedStackPane(p, 100)
	if !strings.Contains(line, green) {
		t.Fatalf("printing pane: %q, want the capital B rendered green (%q)", line, green)
	}
	if strings.Count(line, "\x1b[38;5;42m") != 1 {
		t.Fatalf("printing pane: %q, want exactly one green run", line)
	}
	if plain := ansi.Strip(line); !strings.Contains(plain, "aBc-der..... | Shell.. | builder") {
		t.Fatalf("printing pane text: %q, want the title text unchanged around the capital", plain)
	}
	m, p = collapsedModel("abc-der", "builder")
	m.noteOutput([]string{"pane-2"}, time.Now().Add(-3*time.Second))
	if line := m.renderCollapsedStackPane(p, 100); strings.Contains(line, "\x1b[38;5;42m") {
		t.Fatalf("quiet pane: %q, want no green", line)
	}
}
