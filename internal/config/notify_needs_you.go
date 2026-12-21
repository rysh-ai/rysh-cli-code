// SPDX-License-Identifier: Apache-2.0

package config

import (
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// NotifyNeedsYouConfig is the daemon-side "needs you" notifier (gap02 / G6,
// internal/needsyou). It is opt-in: nothing is sent unless Webhook, Command
// or Assistant is set.
//
//	notify:
//	  needs_you:
//	    after: 60s        # still needing you this long → alert (0 = at once)
//	    cooldown: 5m      # at most one alert per pane per cooldown
//	    done_after: 3m    # a run this long that ends → "done" alert (0/unset = off)
//	    webhook: ${RYSH_NOTIFY_URL}            # POST a JSON document
//	    command: ["ntfy", "publish", "topic"]  # argv, no shell
//	    assistant: assistant                   # tell the owner over their DM with this humanoid (E33, design 086)
//	    push: rysh                             # browsers that turned on notifications in the web UI (W5)
//	    approve: phone                         # your own held calls may be approved from rysh.ai (SC-C5b; deny always may)
type NotifyNeedsYouConfig struct {
	After    time.Duration
	Cooldown time.Duration
	// DoneAfter turns on "task done" alerts for runs at least this long; 0 is
	// off (gap02 slice 2).
	DoneAfter time.Duration
	// Webhook is kept as written: a ${NAME} reference is resolved when the
	// daemon starts, so the URL's secret never sits in the config.
	Webhook string
	Command []string
	// Assistant names a humanoid that tells its owner, over the owner's own
	// DM with the bot (E33 slice E1, design 086).
	Assistant string
	// Push "rysh" sends to the browsers that subscribed in the web UI, through the rysh server named by
	// upstream (row W5, W-G1). The only known value.
	Push string
	// ApprovePhone (`approve: phone`) lets rysh.ai approve the user's own
	// held calls; without it they can only be denied there. Its own opt-in,
	// never implied by Push (SC-C5b C5-1, security-lead ledger 437).
	ApprovePhone bool
	// AgentHealth is the stuck-agent alarm (AGENT-HEALTH); zero = off.
	AgentHealth AgentHealthConfig
	// Rules are the per-pane `notify.rules` (NOTIFY-RULES); none = as before.
	Rules []NotifyRule
	// Problems are values that were ignored (a bad duration). The daemon
	// logs them and `rysh notify test` prints them; neither stops anything.
	Problems []string
}

// Enabled reports whether any sink is configured.
func (n NotifyNeedsYouConfig) Enabled() bool {
	return strings.TrimSpace(n.Webhook) != "" || len(n.Command) > 0 || n.Assistant != "" || n.Push != ""
}

// AgentHealthConfig is `notify.needs_you.agent_health` (AGENT-HEALTH):
//
//	agent_health:
//	  no_output: 10m   # a turn open this long with no output → "stuck" (0/unset = off)
//	  idle: 30m        # idle at its prompt this long → "idle" (0/unset = off)
//	  repeat: 4        # the same tool call this many times in a row → "loop" (0/unset = off)
//	  restart: nudge   # allow the nudge (interrupt + "continue"); unset = off, never a kill
//
// The nudge is Escape, then "continue", then Enter, and only for "stuck" or
// "loop". Escape also interrupts a tool call that is still running with no
// output (a long build or test run), so set no_output above your longest
// quiet run. Text half typed in the pane is not cleared: "continue" is added to
// it and the line is sent.
type AgentHealthConfig struct {
	NoOutput, Idle time.Duration
	Repeat         int
	Restart        bool
}

// On reports whether any check is on.
func (h AgentHealthConfig) On() bool { return h.NoOutput > 0 || h.Idle > 0 || h.Repeat > 1 }

func defaultNotifyNeedsYou() NotifyNeedsYouConfig {
	return NotifyNeedsYouConfig{After: 60 * time.Second, Cooldown: 5 * time.Minute}
}

// NotifyRule is one `notify.rules` entry (internal/needsyou/rules.go).
//
//	notify:
//	  rules:
//	    - pane: "build-*"
//	      blocked_after: 10m
//	      on: [needs_you, tests_failed]
//	      quiet: "22:00-07:00"
//	      urgent: approvals   # or none
type NotifyRule struct {
	Pane          string
	BlockedAfter  time.Duration
	On            []string
	Quiet         string
	HoldApprovals bool // urgent: none
	// CostOverLevel is the lowest spend level a cost_over rule sends
	// (on: cost_over:<pct>); 0 = every notify.spend level.
	CostOverLevel int
}

type ryshNotify struct {
	NeedsYou    ryshNotifyNeedsYou    `yaml:"needs_you"`
	DailyReport ryshNotifyDailyReport `yaml:"daily_report"`
	Rules       []ryshNotifyRule      `yaml:"rules"`
	// Spend is read as text, so a bad entry is a Problem, not a load error.
	Spend []string `yaml:"spend"`
}

type ryshNotifyRule struct {
	Pane         string   `yaml:"pane"`
	BlockedAfter string   `yaml:"blocked_after"`
	On           []string `yaml:"on"`
	Quiet        string   `yaml:"quiet"`
	Urgent       string   `yaml:"urgent"`
}

type ryshNotifyNeedsYou struct {
	After     string   `yaml:"after"`
	Cooldown  string   `yaml:"cooldown"`
	DoneAfter string   `yaml:"done_after"`
	Webhook   string   `yaml:"webhook"`
	Command   []string `yaml:"command"`
	Assistant string   `yaml:"assistant"`
	Push      string   `yaml:"push"`
	Approve   string   `yaml:"approve"`
	// AgentHealth is applied by applyAgentHealth.
	AgentHealth ryshAgentHealth `yaml:"agent_health"`
}

type ryshAgentHealth struct {
	NoOutput string `yaml:"no_output"`
	Idle     string `yaml:"idle"`
	Repeat   int    `yaml:"repeat"`
	Restart  string `yaml:"restart"`
}

func applyNotifyNeedsYou(n *NotifyNeedsYouConfig, f ryshNotifyNeedsYou) {
	dur := func(key, v string, dst *time.Duration) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			n.Problems = append(n.Problems, fmt.Sprintf("notify.needs_you.%s: %q is not a duration; using %s", key, v, *dst))
			return
		}
		*dst = d
	}
	dur("after", f.After, &n.After)
	dur("cooldown", f.Cooldown, &n.Cooldown)
	dur("done_after", f.DoneAfter, &n.DoneAfter)
	if w := strings.TrimSpace(f.Webhook); w != "" {
		n.Webhook = w
	}
	if len(f.Command) > 0 && strings.TrimSpace(f.Command[0]) != "" {
		n.Command = append([]string(nil), f.Command...)
	}
	if a := strings.TrimSpace(f.Assistant); a != "" {
		n.Assistant = a
	}
	switch p := strings.TrimSpace(f.Push); p {
	case "":
	case "rysh":
		n.Push = p
	default:
		n.Problems = append(n.Problems, fmt.Sprintf("notify.needs_you.push: %q is not known (use rysh); push is off", p))
	}
	h := f.AgentHealth
	dur("agent_health.no_output", h.NoOutput, &n.AgentHealth.NoOutput)
	dur("agent_health.idle", h.Idle, &n.AgentHealth.Idle)
	if h.Repeat > 1 {
		n.AgentHealth.Repeat = h.Repeat
	}
	switch r := strings.TrimSpace(h.Restart); r {
	case "":
	case "nudge":
		n.AgentHealth.Restart = true
	default:
		n.AgentHealth.Restart = false
		n.Problems = append(n.Problems, fmt.Sprintf("notify.needs_you.agent_health.restart: %q is not known (use nudge); restart is off", r))
	}
	switch a := strings.TrimSpace(f.Approve); a {
	case "":
	case "phone":
		n.ApprovePhone = true
	default:
		n.Problems = append(n.Problems, fmt.Sprintf("notify.needs_you.approve: %q is not known (use phone); approve from the phone is off", a))
	}
}

// notifyRuleTriggers are the `on:` words a rule may use; cost_over may carry
// a level, cost_over:<pct>.
var notifyRuleTriggers = map[string]bool{"needs_you": true, "tests_failed": true, "cost_over": true}

// applyNotifyRules parses `notify.rules`. A bad value is dropped from its rule
// and reported; the rule itself is kept, and a typo never holds back more
// than written (a bad quiet window is no window, a bad urgent keeps approvals
// urgent).
func applyNotifyRules(n *NotifyNeedsYouConfig, rules []ryshNotifyRule) {
	if len(rules) > 0 {
		n.Rules = nil // a later config file's list replaces an earlier one
	}
	for i, f := range rules {
		key := fmt.Sprintf("notify.rules[%d]", i)
		r := NotifyRule{Pane: strings.TrimSpace(f.Pane)}
		if _, err := path.Match(r.Pane, ""); err != nil {
			n.Problems = append(n.Problems, fmt.Sprintf("%s.pane: %q is not a glob; the rule is skipped", key, r.Pane))
			continue
		}
		if v := strings.TrimSpace(f.BlockedAfter); v != "" {
			d, err := time.ParseDuration(v)
			if err != nil || d < 0 {
				n.Problems = append(n.Problems, fmt.Sprintf("%s.blocked_after: %q is not a duration; using needs_you.after", key, v))
			} else {
				r.BlockedAfter = d
			}
		}
		for _, on := range f.On {
			on = strings.TrimSpace(on)
			if lv, ok := strings.CutPrefix(on, "cost_over:"); ok {
				pct, err := strconv.Atoi(strings.TrimSpace(lv))
				if err != nil || pct < 1 || pct > 100 {
					n.Problems = append(n.Problems, fmt.Sprintf("%s.on: %q is not cost_over:<1-100>; ignored", key, on))
					continue
				}
				r.CostOverLevel, on = pct, "cost_over"
			}
			if !notifyRuleTriggers[on] {
				n.Problems = append(n.Problems, fmt.Sprintf("%s.on: %q is not known (use needs_you, tests_failed, cost_over[:<pct>]); ignored", key, on))
				continue
			}
			r.On = append(r.On, on)
		}
		if q := strings.TrimSpace(f.Quiet); q != "" {
			if _, _, ok := parseQuietWindow(q); ok {
				r.Quiet = q
			} else {
				n.Problems = append(n.Problems, fmt.Sprintf("%s.quiet: %q is not HH:MM-HH:MM; no quiet hours", key, q))
			}
		}
		switch u := strings.TrimSpace(f.Urgent); u {
		case "", "approvals":
		case "none":
			r.HoldApprovals = true
		default:
			n.Problems = append(n.Problems, fmt.Sprintf("%s.urgent: %q is not known (use approvals or none); approvals stay urgent", key, u))
		}
		n.Rules = append(n.Rules, r)
	}
}

// parseQuietWindow reads "HH:MM-HH:MM" as minutes of the day (as needsyou.quietWindow does). The window may
// cross midnight; start == end is no window.
func parseQuietWindow(s string) (start, end int, ok bool) {
	a, b, found := strings.Cut(s, "-")
	if !found {
		return 0, 0, false
	}
	parse := func(v string) (int, bool) {
		t, err := time.Parse("15:04", strings.TrimSpace(v))
		if err != nil {
			return 0, false
		}
		return t.Hour()*60 + t.Minute(), true
	}
	start, ok1 := parse(a)
	end, ok2 := parse(b)
	if !ok1 || !ok2 || start == end {
		return 0, 0, false
	}
	return start, end, true
}

// applyNotifySpend reads notify.spend (SPEND-ALERT): unset keeps the default
// levels, an empty list turns spend alerts off, and an entry that is not a
// whole percentage from 1 to 100 is a Problem that drops only itself.
func applyNotifySpend(cfg *Config, f []string) {
	if f == nil {
		return
	}
	levels := []int{}
	seen := map[int]bool{}
	for _, v := range f {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < 1 || n > 100 {
			cfg.NotifyNeedsYou.Problems = append(cfg.NotifyNeedsYou.Problems,
				fmt.Sprintf("notify.spend: %q is not a percentage from 1 to 100; ignored", v))
			continue
		}
		if !seen[n] {
			seen[n] = true
			levels = append(levels, n)
		}
	}
	sort.Ints(levels)
	cfg.NotifySpend = levels
}

// SetNeedsYouAssistantIfUnset writes `notify.needs_you.assistant: <name>` into
// the config at path, keeping its comments, unless a `notify.needs_you` block
// is already there (E33 Q-E33-2: `rysh setup` turns the chat alert on for a
// new assistant and never changes a needs-you choice the owner already made).
// It reports whether it wrote.
func SetNeedsYouAssistantIfUnset(path, name string) (bool, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return false, fmt.Errorf("humanoid name is empty")
	}
	root, doc, err := loadConfigDoc(path)
	if err != nil {
		return false, err
	}
	notify := mappingValue(doc, "notify")
	if notify == nil {
		notify = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		doc.Content = append(doc.Content, scalarNode("notify"), notify)
	} else if notify.Kind != yaml.MappingNode {
		return false, fmt.Errorf("config `notify` is not a mapping")
	}
	if mappingValue(notify, "needs_you") != nil {
		return false, nil
	}
	needsYou := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	setMappingKey(needsYou, "assistant", name)
	notify.Content = append(notify.Content, scalarNode("needs_you"), needsYou)
	return true, writeConfigDoc(path, root)
}
