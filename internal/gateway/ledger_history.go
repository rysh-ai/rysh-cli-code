// SPDX-License-Identifier: Apache-2.0

package gateway

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	sharedmsg "github.com/rysh-ai/rysh-cli-shared/msg"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
	"github.com/rysh-ai/rysh-cli-code/internal/usagehist"
)

// ---- T-1: usage history upload (design 096, security-lead 493 UH-5) -------
//
// Day totals per harness and model ride the usage batch only while governance
// is on (Enabled) AND the workspace admin's history setting answers on. They
// carry no workspace, path, pane, session or text (sharedmsg.GatewayModelDay
// has no field for one). Each day is an absolute total recomputed from the
// records, so the server replaces the day's row and a resent day never adds.

const (
	// HistoryInterval is how often the setting is read and the days re-sent.
	HistoryInterval = 15 * time.Minute
	// historyFirstDays is the window of the first upload after a start or
	// after the admin turns history on; later uploads re-send the last days
	// only (today is still growing, yesterday may have closed late).
	historyFirstDays = 30
	historyNextDays  = 2
	// MaxModelDaysPerBatch matches the server's per-batch bound (T-2): a
	// longer list keeps the newest days.
	MaxModelDaysPerBatch = 5000
	// MaxLimitsPerBatch matches the server's bound on limit readings (T3-6).
	MaxLimitsPerBatch = 32
)

// SetHistorySource installs what builds the day totals for the last n days.
// Call before Start.
func (c *LedgerClient) SetHistorySource(fn func(days int) []sharedmsg.GatewayModelDay) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.historySource = fn
	c.mu.Unlock()
}

// HistoryUploading reports whether the last read of the admin's setting said
// on (and governance is on).
func (c *LedgerClient) HistoryUploading() bool {
	if c == nil || !c.Enabled() {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.historyOn
}

// PullHistorySetting reads the workspace admin's history setting with the
// workspace key. Anything but a 200 that says upload true (the server flag
// off answers 404, an unreachable server, an unreadable body) is off.
func (c *LedgerClient) PullHistorySetting(ctx context.Context) bool {
	on := c.readHistorySetting(ctx)
	c.mu.Lock()
	if on && !c.historyOn {
		c.historySent = false // turned on again: the next upload is the full window
	}
	c.historyOn = on
	if !on {
		c.pendingDays, c.pendingLimits = nil, nil
		c.pendingActivity, c.pendingPRs = nil, nil
	}
	c.mu.Unlock()
	return on
}

func (c *LedgerClient) readHistorySetting(ctx context.Context) bool {
	if err := localonly.Check("gateway"); err != nil {
		return false
	}
	if !c.Enabled() {
		return false
	}
	url := strings.TrimRight(c.cfg.URL, "/") +
		"/api/workspaces/" + c.cfg.Workspace + "/gateway/usage/history/settings"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	c.authorize(req)
	resp, err := c.httpDo(req)
	if err != nil {
		slog.Debug("gateway: usage history setting unreadable, history upload off", "err", err)
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var body struct {
		Upload bool `json:"upload"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&body); err != nil {
		return false
	}
	return body.Upload
}

// QueueHistory builds the day totals and queues them for the next batch,
// replacing any not yet sent (they are absolute totals, so the newer set is
// the whole truth). A no-op while history upload is off.
func (c *LedgerClient) QueueHistory() {
	if c == nil || !c.Enabled() {
		return
	}
	c.mu.Lock()
	on, src, lim, act, days := c.historyOn, c.historySource, c.limitsSource, c.activitySource, historyNextDays
	if !c.historySent {
		days = historyFirstDays
	}
	c.mu.Unlock()
	if !on || (src == nil && act == nil) {
		return
	}
	var md []sharedmsg.GatewayModelDay
	if src != nil {
		md = capModelDays(src(days))
	}
	var activity []sharedmsg.GatewayActivityDay
	if act != nil {
		activity = capActivityDays(act(days))
	}
	var limits []sharedmsg.GatewayLimitReading
	if lim != nil {
		limits = lim() // after src: the same scan's readings (T3-6)
		if len(limits) > MaxLimitsPerBatch {
			limits = limits[:MaxLimitsPerBatch]
		}
	}
	c.mu.Lock()
	if c.historyOn {
		c.pendingDays = md
		c.pendingLimits = limits
		c.pendingActivity = activity
	}
	c.mu.Unlock()
}

// capModelDays keeps at most MaxModelDaysPerBatch rows, newest days first.
func capModelDays(md []sharedmsg.GatewayModelDay) []sharedmsg.GatewayModelDay {
	if len(md) <= MaxModelDaysPerBatch {
		return md
	}
	sort.SliceStable(md, func(i, j int) bool { return md[i].Date < md[j].Date })
	return md[len(md)-MaxModelDaysPerBatch:]
}

// ModelDaysFrom turns a joined usage history scan into upload rows: the
// workspace is dropped (rows that differ only by it are summed), ledger rows
// go as model "ledger" from source ledger, harness and model names outside the
// UH-2 set become "other", and the proxy-saw cross-check is never sent.
func ModelDaysFrom(s usagehist.Scan) []sharedmsg.GatewayModelDay {
	type key struct{ date, harness, model, source string }
	sum := map[key]*sharedmsg.GatewayModelDay{}
	var order []key
	for _, r := range s.Rows {
		k := key{date: r.Day, harness: sharedmsg.ModelDayLabel(r.Harness), model: sharedmsg.ModelDayLabel(r.Model), source: sharedmsg.ModelDaySourceHarness}
		if r.Model == usagehist.LedgerModel {
			k.model, k.source = sharedmsg.ModelDayModelLedger, sharedmsg.ModelDaySourceLedger
		}
		d := sum[k]
		if d == nil {
			d = &sharedmsg.GatewayModelDay{Date: k.date, Harness: k.harness, Model: k.model, Source: k.source}
			sum[k] = d
			order = append(order, k)
		}
		d.In += r.In
		d.Out += r.Out
		d.CacheRead += r.CacheRead
		d.CacheWrite += r.CacheWrite
		d.Replies += r.Replies
		d.CostMicroUSD += r.CostMicroUSD
	}
	sort.Slice(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if a.date != b.date {
			return a.date < b.date
		}
		if a.harness != b.harness {
			return a.harness < b.harness
		}
		if a.model != b.model {
			return a.model < b.model
		}
		return a.source < b.source
	})
	out := make([]sharedmsg.GatewayModelDay, 0, len(order))
	for _, k := range order {
		out = append(out, *sum[k])
	}
	return out
}
