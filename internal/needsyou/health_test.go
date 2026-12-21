// SPDX-License-Identifier: Apache-2.0

package needsyou

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

var healthT0 = time.Date(2026, 12, 5, 21, 0, 0, 0, time.UTC)

func healthCfg() HealthConfig {
	return HealthConfig{NoOutput: 10 * time.Minute, Idle: 30 * time.Minute, Repeat: 4, Cooldown: time.Hour}
}

func reasons(as []HealthAlert) string {
	var b []string
	for _, a := range as {
		b = append(b, a.ID+":"+a.Reason)
	}
	return strings.Join(b, ",")
}

// A turn open with no output for NoOutput is raised once, not on every look.
func TestHealthFlagsNoOutputDuringOpenTurn(t *testing.T) {
	h := NewHealth(healthCfg())
	s := HealthSample{ID: "p1", Name: "builder", TurnOpen: true, OutputAt: healthT0}
	if got := h.Observe(healthT0.Add(9*time.Minute), []HealthSample{s}); len(got) != 0 {
		t.Fatalf("9 min quiet raised %s, want nothing", reasons(got))
	}
	if got := reasons(h.Observe(healthT0.Add(11*time.Minute), []HealthSample{s})); got != "p1:"+HealthStuck {
		t.Fatalf("11 min quiet = %q, want p1:stuck", got)
	}
	if got := h.Observe(healthT0.Add(12*time.Minute), []HealthSample{s}); len(got) != 0 {
		t.Errorf("same raise sent twice: %s", reasons(got))
	}
	// A shell command running, or a usage limit, is not stuck.
	h2 := NewHealth(healthCfg())
	sh := s
	sh.ID, sh.Waiting = "p2", "shell"
	lim := s
	lim.ID, lim.UsageLimited = "p3", true
	if got := h2.Observe(healthT0.Add(time.Hour), []HealthSample{sh, lim}); len(got) != 0 {
		t.Errorf("shell or usage-limited panes raised: %s", reasons(got))
	}
}

// The same tool call Repeat times in a row is a loop; varied calls are not.
func TestHealthFlagsRepeatedIdenticalToolCall(t *testing.T) {
	h := NewHealth(healthCfg())
	at := healthT0.Add(time.Minute)
	loop := HealthSample{ID: "p1", TurnOpen: true, OutputAt: at,
		ToolCalls: []string{"Read a.go", "Bash go test", "Bash go test", "Bash go test", "Bash go test"}}
	busy := HealthSample{ID: "p2", TurnOpen: true, OutputAt: at,
		ToolCalls: []string{"Bash go test", "Edit a.go", "Bash go test", "Edit a.go", "Bash go test"}}
	if got := reasons(h.Observe(at, []HealthSample{loop, busy})); got != "p1:"+HealthLoop {
		t.Fatalf("raises = %q, want p1:loop only", got)
	}
}

// A pane answered (output again, or the turn closed) before the limit is not raised,
// and a new quiet spell starts the count over.
func TestHealthNoAlertWhenPersonAnswersFirst(t *testing.T) {
	h := NewHealth(healthCfg())
	s := HealthSample{ID: "p1", TurnOpen: true, OutputAt: healthT0}
	h.Observe(healthT0.Add(8*time.Minute), []HealthSample{s})
	s.OutputAt = healthT0.Add(9 * time.Minute)
	if got := h.Observe(healthT0.Add(11*time.Minute), []HealthSample{s}); len(got) != 0 {
		t.Fatalf("answered pane raised: %s", reasons(got))
	}
	idle := HealthSample{ID: "p2", OutputAt: healthT0}
	if got := h.Observe(healthT0.Add(29*time.Minute), []HealthSample{idle}); len(got) != 0 {
		t.Fatalf("29 min idle raised: %s", reasons(got))
	}
	if got := reasons(h.Observe(healthT0.Add(31*time.Minute), []HealthSample{idle})); got != "p2:"+HealthIdle {
		t.Fatalf("31 min idle = %q, want p2:idle", got)
	}
}

// Restart is only a nudge, and only with the policy on.
func TestHealthRestartRefusedWithoutPolicy(t *testing.T) {
	a := HealthAlert{ID: "p1", Name: "builder", Reason: HealthStuck}
	if _, err := NewHealth(healthCfg()).RestartPlan(a); !errors.Is(err, ErrRestartNotAllowed) {
		t.Fatalf("restart without policy: err = %v, want ErrRestartNotAllowed", err)
	}
	cfg := healthCfg()
	cfg.Restart = true
	n, err := NewHealth(cfg).RestartPlan(a)
	if err != nil || !n.Interrupt || n.Text != "continue" {
		t.Fatalf("restart with policy = %+v, %v; want interrupt + continue", n, err)
	}
}

// No screen or tool text in an alert, and a name is capped and cleaned like Watcher's.
func TestHealthAlertCarriesNoScreenText(t *testing.T) {
	h := NewHealth(healthCfg())
	secret := "Bash curl -H token=SHOULD-NOT-LEAVE"
	s := HealthSample{ID: "p1-very-long-pane-id", Name: "agent\x1b[31m" + strings.Repeat("n", 60), TurnOpen: true,
		OutputAt: healthT0, ToolCalls: []string{secret, secret, secret, secret}}
	got := h.Observe(healthT0.Add(time.Minute), []HealthSample{s})
	if len(got) != 1 {
		t.Fatalf("raises = %q, want one loop", reasons(got))
	}
	all := fmt.Sprintf("%+v", got[0])
	if strings.Contains(all, "SHOULD-NOT-LEAVE") || strings.Contains(all, "curl") || strings.Contains(all, "\x1b") {
		t.Errorf("alert carries tool or control text: %q", all)
	}
	if n := len([]rune(got[0].Name)); n > nameMax {
		t.Errorf("name is %d runes, want at most %d", n, nameMax)
	}
}

// A pane waiting on a person (approval, question, a reply) is the Watcher's raise, never also stuck, looping or
// idle here (15807 F-1).
func TestHealthNotRaisedWhileWaitingOnAPerson(t *testing.T) {
	h := NewHealth(healthCfg())
	var samples []HealthSample
	for _, w := range []string{"ask", "allow", "reply"} {
		samples = append(samples,
			HealthSample{ID: "turn-" + w, TurnOpen: true, OutputAt: healthT0, Waiting: w},
			HealthSample{ID: "loop-" + w, TurnOpen: true, OutputAt: healthT0, Waiting: w,
				ToolCalls: []string{"Bash go test", "Bash go test", "Bash go test", "Bash go test"}},
			HealthSample{ID: "idle-" + w, OutputAt: healthT0, Waiting: w})
	}
	if got := h.Observe(healthT0.Add(2*time.Hour), samples); len(got) != 0 {
		t.Errorf("panes waiting on a person raised: %s", reasons(got))
	}
}
