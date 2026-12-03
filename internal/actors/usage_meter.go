// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strconv"
	"time"

	"github.com/asynkron/protoactor-go/actor"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/usage"
)

// usage_meter.go — SC-E6. The live per-pane meter: after each metered call the
// ledger publishes the pane's context fill, today's estimated cost and tokens,
// and its budget use as pane metadata (meter.*), the API desktop and web read.
// The limit reset is already pane meta (usage_limit.reset_at, PR-40).
//
// At most one publish per pane every meterInterval; a call inside the window
// schedules one flush, so the last value always lands. meter.* keys are
// reserved (pane_meta_grant.go): only the ledger writes them.

const meterInterval = 2 * time.Second

// Meter keys (docs/pane-meter.md). An empty value deletes the key.
const (
	meterContextTokens = "meter.context_tokens"
	meterContextWindow = "meter.context_window"
	meterContextPct    = "meter.context_pct"
	meterTokensToday   = "meter.tokens_today"
	meterCostToday     = "meter.cost_today_micro_usd"
	meterBudgetTokens  = "meter.budget_tokens"
	meterBudgetPct     = "meter.budget_pct"
	meterBudgetUSD     = "meter.budget_micro_usd"
	meterBudgetUSDPct  = "meter.budget_usd_pct"
)

// usageMeterFlush asks the ledger to publish a pane's held meter.
type usageMeterFlush struct{ pane string }

// paneMeterState is what the next publish of one pane says.
type paneMeterState struct {
	context int64
	model   string
	today   *usageAgg
	last    time.Time // last publish
	pending bool      // a flush is scheduled
}

func (u *UsageActor) meterClock() time.Time {
	if u.meterNow != nil {
		return u.meterNow()
	}
	return time.Now()
}

// noteMeter records a call for the meter and publishes, or schedules a flush.
func (u *UsageActor) noteMeter(rec *msg.MsgUsageRecord, today *usageAgg) {
	if u.meter == nil {
		u.meter = map[string]*paneMeterState{}
	}
	st := u.meter[rec.PaneID]
	if st == nil {
		st = &paneMeterState{}
		u.meter[rec.PaneID] = st
	}
	st.context = int64(rec.InTokens + rec.CacheRead + rec.CacheWrite)
	st.model = rec.Model
	st.today = today
	now := u.meterClock()
	if wait := meterInterval - now.Sub(st.last); !st.last.IsZero() && wait > 0 {
		if !st.pending {
			st.pending = true
			pane := rec.PaneID
			u.scheduleMeter(wait, func() { u.sendSelf(&usageMeterFlush{pane: pane}) })
		}
		return
	}
	u.publishMeter(rec.PaneID, st, now)
}

// flushMeter publishes a pane's held meter (the scheduled flush).
func (u *UsageActor) flushMeter(pane string) {
	if st := u.meter[pane]; st != nil && st.pending {
		u.publishMeter(pane, st, u.meterClock())
	}
}

func (u *UsageActor) publishMeter(pane string, st *paneMeterState, now time.Time) {
	st.last, st.pending = now, false
	window, pct := "", ""
	if w, ok := usage.ContextWindow(st.model); ok && st.context <= w {
		window = strconv.FormatInt(w, 10)
		pct = strconv.FormatInt(st.context*100/w, 10)
	}
	var tokens, cost int64
	if st.today != nil {
		tokens, cost = st.today.tokens(), st.today.Cost
	}
	budget, budgetPct := "", ""
	if c := u.ceilings[pane]; c > 0 {
		budget = strconv.FormatInt(c, 10)
		budgetPct = strconv.FormatInt(tokens*100/c, 10)
	}
	budgetUSD, budgetUSDPct := "", ""
	if c := u.usdCeilings[pane]; c > 0 {
		budgetUSD = strconv.FormatInt(c, 10)
		budgetUSDPct = strconv.FormatInt(cost*100/c, 10)
	}
	for _, kv := range [][2]string{
		{meterContextTokens, strconv.FormatInt(st.context, 10)},
		{meterContextWindow, window},
		{meterContextPct, pct},
		{meterTokensToday, strconv.FormatInt(tokens, 10)},
		{meterCostToday, strconv.FormatInt(cost, 10)},
		{meterBudgetTokens, budget},
		{meterBudgetPct, budgetPct},
		{meterBudgetUSD, budgetUSD},
		{meterBudgetUSDPct, budgetUSDPct},
	} {
		u.sendMeter(pane, kv[0], kv[1])
	}
}

func (u *UsageActor) sendMeter(pane, key, val string) {
	if u.meterSend != nil {
		u.meterSend(pane, key, val)
		return
	}
	if u.pub != nil {
		_ = sendPaneMetaAsDaemon(u.pub, pane, key, val)
	}
}

func (u *UsageActor) scheduleMeter(d time.Duration, fn func()) {
	if u.meterSchedule != nil {
		u.meterSchedule(d, fn)
		return
	}
	time.AfterFunc(d, fn)
}

// sendSelf delivers m to the ledger's own mailbox (actor-safe from a timer).
func (u *UsageActor) sendSelf(m interface{}) {
	if u.self != nil && u.system != nil {
		u.system.Root.Send(u.self, m)
	}
}

// meterHooks are the test seams on UsageActor (nil in production).
type meterHooks struct {
	meterNow      func() time.Time
	meterSend     func(pane, key, val string)
	meterSchedule func(time.Duration, func())
	meter         map[string]*paneMeterState
	self          *actor.PID
	system        *actor.ActorSystem
}
