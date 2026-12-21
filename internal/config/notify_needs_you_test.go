// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func loadNotify(t *testing.T, body string) Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rysh.config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := TrustWorkspace(ryshDirForConfig(path), path); err != nil { // the user's own file (WT-3)
		t.Fatal(err)
	}
	return LoadFrom(path)
}

// gap02 (G6): the daemon-side needs-you notifier is opt-in. With no sink it
// is off, and the defaults are 60s / 5m.
func TestNotifyNeedsYouDefaultsOff(t *testing.T) {
	n := loadNotify(t, "ui:\n  shell: bash\n").NotifyNeedsYou
	if n.Enabled() {
		t.Fatalf("enabled with no sink: %+v", n)
	}
	if n.After != 60*time.Second || n.Cooldown != 5*time.Minute {
		t.Fatalf("defaults = %v / %v, want 60s / 5m", n.After, n.Cooldown)
	}
}

func TestNotifyNeedsYouLoadsSinksAndDurations(t *testing.T) {
	n := loadNotify(t, `notify:
  needs_you:
    after: 90s
    cooldown: 10m
    webhook: ${RYSH_NOTIFY_URL}
    command: ["notify-helper", "--topic", "a b"]
`).NotifyNeedsYou
	if !n.Enabled() {
		t.Fatal("not enabled with two sinks")
	}
	if n.After != 90*time.Second || n.Cooldown != 10*time.Minute {
		t.Fatalf("durations = %v / %v", n.After, n.Cooldown)
	}
	if n.Webhook != "${RYSH_NOTIFY_URL}" {
		t.Fatalf("webhook = %q (kept as the reference; resolved at start)", n.Webhook)
	}
	if strings.Join(n.Command, "|") != "notify-helper|--topic|a b" {
		t.Fatalf("command = %q", n.Command)
	}
	if len(n.Problems) != 0 {
		t.Fatalf("problems = %v", n.Problems)
	}
}

func TestNotifyNeedsYouAfterZeroMeansAtOnce(t *testing.T) {
	n := loadNotify(t, "notify:\n  needs_you:\n    after: 0s\n    command: [\"x\"]\n").NotifyNeedsYou
	if n.After != 0 {
		t.Fatalf("after = %v, want 0", n.After)
	}
}

// A typo must neither stop the daemon nor be silent: the default is kept and
// the problem is reported.
func TestNotifyNeedsYouBadDurationKeepsDefaultAndSaysSo(t *testing.T) {
	n := loadNotify(t, "notify:\n  needs_you:\n    after: soon\n    cooldown: -1m\n    command: [\"x\"]\n").NotifyNeedsYou
	if n.After != 60*time.Second || n.Cooldown != 5*time.Minute {
		t.Fatalf("durations = %v / %v, want the defaults", n.After, n.Cooldown)
	}
	if len(n.Problems) != 2 {
		t.Fatalf("problems = %v, want 2", n.Problems)
	}
}

func TestNotifyNeedsYouEmptyCommandIsNoSink(t *testing.T) {
	n := loadNotify(t, "notify:\n  needs_you:\n    command: []\n    webhook: \"  \"\n").NotifyNeedsYou
	if n.Enabled() {
		t.Fatalf("enabled with empty sinks: %+v", n)
	}
}

// gap02 slice 2: "task done" alerts are off by default and turn on with
// notify.needs_you.done_after; they need a sink like every alert.
func TestNotifyDoneAfterOffByDefaultAndLoads(t *testing.T) {
	if n := loadNotify(t, "notify:\n  needs_you:\n    command: [\"x\"]\n").NotifyNeedsYou; n.DoneAfter != 0 {
		t.Fatalf("done_after default = %v, want 0 (off)", n.DoneAfter)
	}
	n := loadNotify(t, "notify:\n  needs_you:\n    done_after: 3m\n    command: [\"x\"]\n").NotifyNeedsYou
	if n.DoneAfter != 3*time.Minute {
		t.Fatalf("done_after = %v, want 3m", n.DoneAfter)
	}
	n = loadNotify(t, "notify:\n  needs_you:\n    done_after: later\n    command: [\"x\"]\n").NotifyNeedsYou
	if n.DoneAfter != 0 || len(n.Problems) != 1 || !strings.Contains(n.Problems[0], "done_after") {
		t.Fatalf("bad done_after: %v / %v", n.DoneAfter, n.Problems)
	}
	if n := loadNotify(t, "notify:\n  needs_you:\n    done_after: 3m\n").NotifyNeedsYou; n.Enabled() {
		t.Fatal("done_after alone is no sink")
	}
}

// E33 slice E1 (design 086): naming a humanoid is a sink of its own.
func TestNotifyNeedsYouAssistantAloneEnables(t *testing.T) {
	n := loadNotify(t, "notify:\n  needs_you:\n    assistant: \" assistant \"\n").NotifyNeedsYou
	if !n.Enabled() || n.Assistant != "assistant" {
		t.Fatalf("assistant sink not loaded: %+v", n)
	}
}

// E33 Q-E33-2 (root ruling 2026-10-28): setup turns the chat alert on only
// where no needs-you block exists yet; an existing one is never touched.
func TestSetNeedsYouAssistantIfUnset(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "rysh.config.yaml")
	if err := os.WriteFile(p, []byte("# keep me\nrysh:\n  session_name: work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	set, err := SetNeedsYouAssistantIfUnset(p, "assistant")
	if err != nil || !set {
		t.Fatalf("set=%v err=%v, want written", set, err)
	}
	raw, _ := os.ReadFile(p)
	if !strings.Contains(string(raw), "# keep me") || !strings.Contains(string(raw), "session_name: work") {
		t.Fatalf("existing content lost:\n%s", raw)
	}
	if n := LoadFrom(p).NotifyNeedsYou; n.Assistant != "assistant" {
		t.Fatalf("assistant = %q", n.Assistant)
	}

	for _, existing := range []string{
		"notify:\n  needs_you:\n    webhook: https://example.invalid/x\n",
		"notify:\n  needs_you: {}\n",
	} {
		if err := os.WriteFile(p, []byte(existing), 0o644); err != nil {
			t.Fatal(err)
		}
		set, err := SetNeedsYouAssistantIfUnset(p, "assistant")
		raw, _ := os.ReadFile(p)
		if err != nil || set || string(raw) != existing {
			t.Fatalf("existing needs_you block changed: set=%v err=%v\n%s", set, err, raw)
		}
	}
}

// AGENT-HEALTH: off by default; restart only on the exact word nudge.
func TestNotifyAgentHealth(t *testing.T) {
	if h := loadNotify(t, "ui:\n  shell: bash\n").NotifyNeedsYou.AgentHealth; h.On() || h.Restart {
		t.Fatalf("default = %+v, want off", h)
	}
	n := loadNotify(t, `notify:
  needs_you:
    push: rysh
    agent_health:
      no_output: 10m
      idle: 30m
      repeat: 4
      restart: nudge
`).NotifyNeedsYou
	if h := n.AgentHealth; h != (AgentHealthConfig{NoOutput: 10 * time.Minute, Idle: 30 * time.Minute, Repeat: 4, Restart: true}) {
		t.Fatalf("agent_health = %+v", h)
	}
	n = loadNotify(t, `notify:
  needs_you:
    push: rysh
    agent_health:
      no_output: soon
      restart: kill
`).NotifyNeedsYou
	if n.AgentHealth.On() || n.AgentHealth.Restart {
		t.Fatalf("bad values turned something on: %+v", n.AgentHealth)
	}
	if len(n.Problems) != 2 || !strings.Contains(n.Problems[0]+n.Problems[1], "agent_health.restart") {
		t.Fatalf("problems = %q, want no_output and restart", n.Problems)
	}
}

// NOTIFY-RULES: notify.rules loads per-pane rules; a bad value is dropped and
// reported, never fatal, and never turns quiet hours on by accident.
func TestNotifyRulesLoad(t *testing.T) {
	n := loadNotify(t, `notify:
  needs_you:
    command: ["x"]
  rules:
    - pane: "build-*"
      blocked_after: 10m
      on: [needs_you, tests_failed]
      quiet: "22:00-07:00"
    - pane: ci
      urgent: none
      quiet: "23:30-06:15"
`).NotifyNeedsYou
	if len(n.Problems) != 0 {
		t.Fatalf("problems = %v", n.Problems)
	}
	if len(n.Rules) != 2 {
		t.Fatalf("rules = %+v, want 2", n.Rules)
	}
	r := n.Rules[0]
	if r.Pane != "build-*" || r.BlockedAfter != 10*time.Minute || strings.Join(r.On, ",") != "needs_you,tests_failed" ||
		r.Quiet != "22:00-07:00" || r.HoldApprovals {
		t.Fatalf("rule 0 = %+v", r)
	}
	if r := n.Rules[1]; r.Pane != "ci" || !r.HoldApprovals || r.Quiet != "23:30-06:15" {
		t.Fatalf("rule 1 = %+v", r)
	}

	n = loadNotify(t, `notify:
  rules:
    - pane: a
      blocked_after: soon
      quiet: "late"
      on: [needs_you, cost_under]
      urgent: maybe
`).NotifyNeedsYou
	if len(n.Problems) != 4 {
		t.Fatalf("problems = %v, want 4 (blocked_after, quiet, on, urgent)", n.Problems)
	}
	if len(n.Rules) != 1 || n.Rules[0].Quiet != "" || n.Rules[0].BlockedAfter != 0 || n.Rules[0].HoldApprovals ||
		strings.Join(n.Rules[0].On, ",") != "needs_you" {
		t.Fatalf("bad values kept: %+v", n.Rules)
	}
}

// security-lead 15570: approvals are urgent in quiet hours by default; only
// urgent: none holds them, and any other value is a Problem (the rule keeps
// approvals urgent).
func TestNotifyRulesUrgentValues(t *testing.T) {
	for _, tc := range []struct {
		urgent   string
		hold     bool
		problems int
	}{
		{"", false, 0},
		{"approvals", false, 0},
		{"none", true, 0},
		{"None", false, 1},
		{"all", false, 1},
		{"no", false, 1},
	} {
		body := "notify:\n  rules:\n    - pane: a\n      quiet: \"22:00-07:00\"\n"
		if tc.urgent != "" {
			body += "      urgent: " + tc.urgent + "\n"
		}
		n := loadNotify(t, body).NotifyNeedsYou
		if len(n.Rules) != 1 || n.Rules[0].HoldApprovals != tc.hold || len(n.Problems) != tc.problems {
			t.Errorf("urgent %q: rules %+v problems %v, want hold=%v and %d problem(s)", tc.urgent, n.Rules, n.Problems, tc.hold, tc.problems)
		}
		if tc.problems == 1 && !strings.Contains(n.Problems[0], "urgent") {
			t.Errorf("urgent %q: problem %q does not name the key", tc.urgent, n.Problems[0])
		}
	}
}

// NOTIFY-RULES step 3: on: cost_over or cost_over:<pct> (1-100) lists the
// trigger and sets the rule's lowest spend level; any other cost_over form is
// a Problem that drops only itself.
func TestNotifyRulesCostOver(t *testing.T) {
	for _, tc := range []struct {
		on       string
		listed   bool
		level    int
		problems int
	}{
		{"cost_over", true, 0, 0},
		{"cost_over:90", true, 90, 0},
		{"cost_over:100", true, 100, 0},
		{"cost_over:0", false, 0, 1},
		{"cost_over:101", false, 0, 1},
		{"cost_over:x", false, 0, 1},
		{"cost_over:", false, 0, 1},
	} {
		n := loadNotify(t, "notify:\n  rules:\n    - pane: a\n      on: [needs_you, \""+tc.on+"\"]\n").NotifyNeedsYou
		if len(n.Rules) != 1 {
			t.Fatalf("on %q: rules %+v, want one", tc.on, n.Rules)
		}
		r := n.Rules[0]
		listed := slices.Contains(r.On, "cost_over")
		if listed != tc.listed || r.CostOverLevel != tc.level || len(n.Problems) != tc.problems || !slices.Contains(r.On, "needs_you") {
			t.Errorf("on %q: rule %+v problems %v, want cost_over listed=%v level %d and %d problem(s)", tc.on, r, n.Problems, tc.listed, tc.level, tc.problems)
		}
		if tc.problems == 1 && !strings.Contains(n.Problems[0], ".on:") {
			t.Errorf("on %q: problem %q does not name the key", tc.on, n.Problems[0])
		}
	}
}
