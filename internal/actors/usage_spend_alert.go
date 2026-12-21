// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"log/slog"
	"math/bits"
	"sort"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// usage_spend_alert.go — SPEND-ALERT (sprint 0.2.26). After each call the
// ledger compares the day's spend with each ceiling the call counts against
// (the pane's tokens, the pane's estimated cost, the tenant's tokens) and, the
// first time a level is reached in a UTC day, publishes one
// msg.MsgUsageSpendAlert for the needs-you notifier. The hard stop at 100 %
// stays checkBudget's: an alert never stops anything.

// defaultSpendLevels are the percentages alerted on when the config names none.
var defaultSpendLevels = []int{75, 90, 100}

// spendAlertedKVKey holds spendAlerted, so a restart does not alert again.
const spendAlertedKVKey = "spend_alerted"

// spendHooks is the alert state on UsageActor.
type spendHooks struct {
	// spendLevels, ascending; empty ⇒ alerts off.
	spendLevels []int
	// spendAlerted["<scope>\x1f<key>\x1f<day>"] is the highest level alerted.
	spendAlerted map[string]int
	// spendSend is the test seam (nil ⇒ publish on the bus).
	spendSend func(*msg.MsgUsageSpendAlert)
}

// SetSpendLevels sets the alert levels (config notify.spend); none turns the
// alerts off. Called before the actor starts, so it races nothing.
func (u *UsageActor) SetSpendLevels(levels []int) {
	seen := map[int]bool{}
	u.spendLevels = nil
	for _, l := range levels {
		if l >= 1 && l <= 100 && !seen[l] {
			seen[l] = true
			u.spendLevels = append(u.spendLevels, l)
		}
	}
	sort.Ints(u.spendLevels)
}

// noteSpend checks the ceilings rec counts against, after rec was added to
// day's aggregates.
func (u *UsageActor) noteSpend(rec *msg.MsgUsageRecord, day string, pane *usageAgg) {
	if len(u.spendLevels) == 0 {
		return
	}
	if c := u.ceilings[rec.PaneID]; c > 0 {
		u.spendCheck(msg.UsageScopePane, rec.PaneID, "", day, pane.tokens(), c)
	}
	if c := u.usdCeilings[rec.PaneID]; c > 0 {
		u.spendCheck(msg.UsageScopePaneUSD, rec.PaneID, "", day, pane.Cost, c)
	}
	if rec.Tenant == "" {
		return
	}
	if c := u.tenantCeilings[rec.Tenant]; c > 0 {
		if agg := u.byDayTenant[day][rec.Tenant]; agg != nil {
			u.spendCheck(msg.UsageScopeTenant, rec.PaneID, rec.Tenant, day, agg.tokens(), c)
		}
	}
}

// spendKey names one ceiling on one day; the tenant scope is keyed by the
// tenant, the pane scopes by the pane.
func spendKey(scope, pane, tenant, day string) string {
	if scope == msg.UsageScopeTenant {
		pane = tenant
	}
	return scope + "\x1f" + pane + "\x1f" + day
}

// spendCheck alerts once at the highest level spent reached, if that level
// was not alerted yet today. Several levels at once (a big call, a ceiling
// lowered below the spend) are one alert.
func (u *UsageActor) spendCheck(scope, pane, tenant, day string, spent, ceiling int64) {
	level := 0
	for _, l := range u.spendLevels {
		if reached(spent, ceiling, l) {
			level = l
		}
	}
	if level == 0 {
		return
	}
	key := spendKey(scope, pane, tenant, day)
	if u.spendAlerted == nil {
		u.spendAlerted = map[string]int{}
	}
	if u.spendAlerted[key] >= level {
		return
	}
	u.spendAlerted[key] = level
	u.persistSpendAlerted()
	a := &msg.MsgUsageSpendAlert{Day: day, PaneID: pane, Scope: scope, Tenant: tenant, Level: level, Spent: spent, Ceiling: ceiling}
	if u.spendSend != nil {
		u.spendSend(a)
		return
	}
	if u.pub != nil {
		if err := u.pub.Send(msg.UsageSpendAlertSubject(), a); err != nil {
			slog.Warn("usage: spend alert not published", "pane", pane, "scope", scope, "level", level, "err", err)
		}
	}
}

// reached reports spent ≥ pct % of ceiling exactly: spent·100 ≥ ceiling·pct
// in 128 bits, so no ceiling overflows and nothing rounds up to a level.
func reached(spent, ceiling int64, pct int) bool {
	if spent <= 0 || ceiling <= 0 {
		return false
	}
	hi1, lo1 := bits.Mul64(uint64(spent), 100)
	hi2, lo2 := bits.Mul64(uint64(ceiling), uint64(pct))
	return hi1 > hi2 || (hi1 == hi2 && lo1 >= lo2)
}

// forgetSpendAlerts starts a pane's levels over for one scope (its ceiling
// changed): the alerts are about the budget it has now.
func (u *UsageActor) forgetSpendAlerts(scope, pane string) {
	prefix := scope + "\x1f" + pane + "\x1f"
	changed := false
	for k := range u.spendAlerted {
		if strings.HasPrefix(k, prefix) {
			delete(u.spendAlerted, k)
			changed = true
		}
	}
	if changed {
		u.persistSpendAlerted()
	}
}

// pruneSpendAlerts drops the levels of days before cutoff (yyyy-mm-dd).
func (u *UsageActor) pruneSpendAlerts(cutoff string) {
	changed := false
	for k := range u.spendAlerted {
		if day := k[strings.LastIndex(k, "\x1f")+1:]; day < cutoff {
			delete(u.spendAlerted, k)
			changed = true
		}
	}
	if changed {
		u.persistSpendAlerted()
	}
}

func (u *UsageActor) persistSpendAlerted() {
	if u.kv == nil {
		return
	}
	if data, err := json.Marshal(u.spendAlerted); err == nil {
		_, _ = u.kv.Put(spendAlertedKVKey, data)
	}
}
