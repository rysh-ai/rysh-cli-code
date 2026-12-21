// SPDX-License-Identifier: Apache-2.0

package needsyou

// Per-pane notify rules (NOTIFY-RULES, sprint 0.2.26). `notify.rules` in
// rysh.config.yaml narrows or widens the one global needs-you setup for the
// panes whose given name matches a glob:
//
//	notify:
//	  rules:
//	    - pane: "build-*"      # glob on the pane's given name; "" or "*" = every pane
//	      blocked_after: 10m   # this pane's needs-you delay (default: needs_you.after)
//	      on: [needs_you, tests_failed, cost_over:90]
//	      quiet: "22:00-07:00" # local time; non-urgent alerts wait until it ends
//	      urgent: approvals    # default; "none" holds approvals in quiet hours too
//
// The first matching rule wins. With no rules, behaviour is exactly as before.
// tests_failed is the existing "done" signal with reason failed, sent for a
// matching pane whatever done_after says. cost_over[:<pct>] sends the pane's
// spend alerts (SPEND-ALERT) only at or above that level; a rule without it
// leaves spend alerts as they are. Approvals, and spend at 100 %, stay urgent
// unless a rule says urgent: none, so quiet hours never silently hide a held
// tool call or a stopped budget.

import (
	"path"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// Rule triggers.
const (
	TriggerNeedsYou    = "needs_you"
	TriggerTestsFailed = "tests_failed"
	TriggerCostOver    = "cost_over"
)

// Rule is one notify.rules entry, already parsed by internal/config.
type Rule struct {
	Pane         string        // glob on the pane's given name; "" = every pane
	BlockedAfter time.Duration // 0 = the global after
	On           []string      // triggers; empty = [needs_you]
	Quiet        string        // "HH:MM-HH:MM" in loc; "" = never quiet
	// HoldApprovals (urgent: none) holds approvals in quiet hours as well.
	HoldApprovals bool
	// CostOverLevel (on: cost_over:<pct>) is the lowest spend level sent for
	// the rule's panes; 0 = every configured level. Used only with cost_over.
	CostOverLevel int
}

// rules is the parsed rule list a watcher applies.
type rules struct {
	list []Rule
	loc  *time.Location
}

func newRules(list []Rule, loc *time.Location) *rules {
	if len(list) == 0 {
		return nil
	}
	if loc == nil {
		loc = time.Local
	}
	return &rules{list: list, loc: loc}
}

// match is the first rule whose glob matches the pane name, else nil.
func (rs *rules) match(name string) *Rule {
	if rs == nil {
		return nil
	}
	for i := range rs.list {
		r := &rs.list[i]
		if r.Pane == "" {
			return r
		}
		if ok, err := path.Match(r.Pane, name); err == nil && ok {
			return r
		}
	}
	return nil
}

// anyFires reports whether any rule sends trigger.
func (rs *rules) anyFires(trigger string) bool {
	if rs == nil {
		return false
	}
	for i := range rs.list {
		if rs.list[i].fires(trigger) {
			return true
		}
	}
	return false
}

// fires reports whether r sends trigger; no on: list means needs_you only.
func (r *Rule) fires(trigger string) bool {
	if len(r.On) == 0 {
		return trigger == TriggerNeedsYou
	}
	for _, t := range r.On {
		if t == trigger {
			return true
		}
	}
	return false
}

// quietAt reports whether now falls in r's quiet window, read in loc. A
// window that does not parse is no window (config reported it).
func (r *Rule) quietAt(now time.Time, loc *time.Location) bool {
	start, end, ok := quietWindow(r.Quiet)
	if !ok {
		return false
	}
	t := now.In(loc)
	m := t.Hour()*60 + t.Minute()
	if start < end {
		return m >= start && m < end
	}
	return m >= start || m < end
}

// holds reports whether an alert with reason must wait for quiet hours to end.
// Approvals are urgent unless the rule says urgent: none.
func (r *Rule) holds(now time.Time, loc *time.Location, reason string) bool {
	if !r.quietAt(now, loc) {
		return false
	}
	return reason != domain.AttentionReasonApproval || r.HoldApprovals
}

// quietWindow reads "HH:MM-HH:MM" as minutes of the day (as internal/config
// does when it checks the value).
func quietWindow(s string) (start, end int, ok bool) {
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

// WithRules makes w apply rules, with quiet hours read in loc.
func (w *Watcher) WithRules(list []Rule, loc *time.Location) *Watcher {
	w.rules = newRules(list, loc)
	return w
}

// WithRules makes w apply rules (tests_failed, quiet hours), read in loc.
func (w *DoneWatcher) WithRules(list []Rule, loc *time.Location) *DoneWatcher {
	w.rules = newRules(list, loc)
	return w
}

// spendFilter applies notify.rules to spend alerts (NOTIFY-RULES step 3).
// A matching rule with cost_over sends only levels at or above its
// CostOverLevel; a rule without cost_over leaves the levels as they are. In
// the rule's quiet hours a spend alert below 100 waits (the highest per pane
// and scope) and goes out when they end; 100 is urgent, like an approval,
// unless the rule says urgent: none.
type spendFilter struct {
	rules *rules
	held  map[string]Alert
}

func newSpendFilter(list []Rule, loc *time.Location) *spendFilter {
	return &spendFilter{rules: newRules(list, loc), held: map[string]Alert{}}
}

// Offer returns the alerts to send now for spend alert a.
func (f *spendFilter) Offer(now time.Time, a Alert) []Alert {
	r := f.rules.match(a.PaneName)
	if r == nil {
		return []Alert{a}
	}
	if r.fires(TriggerCostOver) && a.Level < r.CostOverLevel {
		return nil
	}
	if r.quietAt(now, f.rules.loc) && (a.Level < 100 || r.HoldApprovals) {
		k := a.PaneID + "\x00" + a.Scope + "\x00" + a.Tenant
		if h, ok := f.held[k]; !ok || a.Level > h.Level {
			f.held[k] = a
		}
		return nil
	}
	return []Alert{a}
}

// Due returns the held spend alerts whose quiet hours have ended by now, once
// each. They are held in memory only: a restart in quiet hours drops them.
func (f *spendFilter) Due(now time.Time) []Alert {
	var out []Alert
	for k, a := range f.held {
		if r := f.rules.match(a.PaneName); r != nil && r.quietAt(now, f.rules.loc) {
			continue
		}
		out = append(out, a)
		delete(f.held, k)
	}
	return out
}
