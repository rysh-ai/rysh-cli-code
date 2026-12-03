// SPDX-License-Identifier: Apache-2.0

package daemontest_test

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/rysh-ai/rysh-cli-code/internal/bus"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/daemontest"
	msgpkg "github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/session"
	"github.com/rysh-ai/rysh-cli-code/internal/tui"
)

// QA-38 (video story 045, 2026-11-09): after the Ctrl+P n key (split right)
// the new lane opened, but the TUI kept the focus on the original pane, so the
// next line typed went there. It moved to the new lane at a53bf8c. This drives
// the real TUI model in a real (headless) Bubble Tea program against a real
// daemon with the tape's own keys, then types a line and checks which pane's
// shell ran it: each pane writes a file named after its own $RYSH_PANE.
func TestSplitRightKeyMovesFocusToTheNewLane(t *testing.T) {
	s := daemontest.Fresh(t)
	first := splitPaneIDs(t, s)
	if len(first) != 1 {
		t.Fatalf("a fresh session should have one pane, got %v", first)
	}

	cfg := config.LoadFrom(s.Config)
	st, err := session.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := st.Get(s.Name)
	if err != nil {
		t.Fatal(err)
	}
	// As `rysh attach` does: every subject the TUI uses carries the session
	// prefix (a process-wide setting; this package's other tests use the CLI).
	msgpkg.SetSessionPrefix(s.Name)
	b, err := bus.New(bus.Config{
		Mode: "external", URL: fmt.Sprintf("nats://127.0.0.1:%d", rec.NATSPort),
		SessionName: s.Name, Attach: true,
	})
	if err != nil {
		t.Fatalf("connect to the test session: %v", err)
	}
	t.Cleanup(b.Close)
	cfg.SessionName = s.Name
	logw := io.Discard
	if f := os.Getenv("QA38_TUI_LOG"); f != "" {
		lf, err := os.Create(f)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { lf.Close() })
		logw = lf
	}
	logger := slog.New(slog.NewTextHandler(logw, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if logw != io.Discard { // the TUI logs through the default logger
		prev := slog.Default()
		slog.SetDefault(logger)
		t.Cleanup(func() { slog.SetDefault(prev) })
	}
	model, err := tui.NewModel(cfg, logger, b)
	if err != nil {
		t.Fatalf("tui.NewModel: %v", err)
	}
	p := tea.NewProgram(model, tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithoutRenderer())
	done := make(chan struct{})
	go func() { _, _ = p.Run(); close(done) }()
	t.Cleanup(func() { p.Quit(); <-done })

	p.Send(tea.WindowSizeMsg{Width: 200, Height: 50})
	time.Sleep(2 * time.Second)

	// The tape: Ctrl+P, n (split right), wait, Escape.
	p.Send(tea.KeyMsg{Type: tea.KeyCtrlP})
	time.Sleep(300 * time.Millisecond)
	p.Send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	time.Sleep(4 * time.Second)
	p.Send(tea.KeyMsg{Type: tea.KeyEscape})
	time.Sleep(500 * time.Millisecond)

	all := splitPaneIDs(t, s)
	if len(all) != 2 {
		t.Fatalf("the split did not create a second pane: %v", all)
	}
	var newPane string
	for _, id := range all {
		if id != first[0] {
			newPane = id
		}
	}

	// Type a line through the TUI: whichever pane has the focus runs it.
	dir := t.TempDir()
	line := "printf x > " + dir + "/\"$RYSH_PANE\""
	for _, r := range line {
		p.Send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	p.Send(tea.KeyMsg{Type: tea.KeyEnter})

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(dir, newPane)); err == nil {
			return // the new lane had the focus
		}
		if _, err := os.Stat(filepath.Join(dir, first[0])); err == nil {
			t.Fatalf("after Ctrl+P n the line ran in the ORIGINAL pane %s, not the new lane's pane %s", first[0], newPane)
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("no pane ran the typed line within 15s (new %s, original %s)", newPane, first[0])
}

var splitPaneIDRe = regexp.MustCompile(`\[\d+\]\s+\S+\s+id=(\S+)`)

func splitPaneIDs(t *testing.T, s *daemontest.Session) []string {
	t.Helper()
	var ids []string
	for _, m := range splitPaneIDRe.FindAllStringSubmatch(s.MustSucceed(t, "##pane list"), -1) {
		ids = append(ids, m[1])
	}
	return ids
}
