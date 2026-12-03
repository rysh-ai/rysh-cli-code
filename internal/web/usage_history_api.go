// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// usage_history_api.go — design 096 H-4, the web and phone usage-history view:
//
//	GET /api/control/usage-history?days=7|30|90   (read, always; default 30)
//	GET /api/control/usage-history?hours=24       (the rolling last 24 hours, T3-6)
//
// It asks this daemon's workspace over the bus (MsgUsageHistoryRequest); the
// reply's workspaces are their last path element only. The body has the shape
// the desktop app's bridge returns: {version, ok, error?, scan?, budgets?};
// budgets (T3-6b) are today's per-pane ceilings from the usage ledger.

// usageHistoryTimeout covers a 90-day scan of many transcripts.
var usageHistoryTimeout = 100 * time.Second

// usageBudgetTimeout bounds the usage ledger round trip for the budgets; the
// ledger is in-process, so only a stuck daemon reaches it.
var usageBudgetTimeout = 3 * time.Second

// usageBudget is one pane's daily ceiling and use today (T3-6b). Stopped: the
// proxy refuses the pane's provider calls now (design 001 section 4.4).
type usageBudget struct {
	Pane            string `json:"pane"`
	Name            string `json:"name,omitempty"`
	CeilingTokens   int64  `json:"ceiling_tokens,omitempty"`
	SpentTokens     int64  `json:"spent_tokens"`
	CeilingMicroUSD int64  `json:"ceiling_micro_usd,omitempty"`
	SpentMicroUSD   int64  `json:"spent_micro_usd,omitempty"`
	Stopped         bool   `json:"stopped"`
}

// usageBudgets asks the usage ledger for today's ceilings. nil when it does
// not answer: the history is then sent without budgets.
func (s *Server) usageBudgets() []usageBudget {
	reply, err := s.pub.Request(msg.UsageInboxSubject(), &msg.MsgUsageSnapshotRequest{Window: "today"}, usageBudgetTimeout)
	if err != nil {
		return nil
	}
	snap, ok := reply.(*msg.MsgUsageSnapshotReply)
	if !ok || snap == nil {
		return nil
	}
	names := map[string]string{}
	for _, a := range snap.ByPane {
		names[a.Key] = a.Label
	}
	out := []usageBudget{}
	for _, c := range snap.Ceilings {
		if c.CeilingTokens <= 0 && c.CeilingMicroUSD <= 0 {
			continue
		}
		out = append(out, usageBudget{
			Pane: c.PaneID, Name: names[c.PaneID],
			CeilingTokens: c.CeilingTokens, SpentTokens: c.SpentTokens,
			CeilingMicroUSD: c.CeilingMicroUSD, SpentMicroUSD: c.SpentMicroUSD,
			Stopped: (c.CeilingTokens > 0 && c.SpentTokens >= c.CeilingTokens) ||
				(c.CeilingMicroUSD > 0 && c.SpentMicroUSD >= c.CeilingMicroUSD),
		})
	}
	return out
}

func usageHistoryFail(c *gin.Context, code int, e string) {
	c.JSON(code, gin.H{"version": 1, "ok": false, "error": e})
}

func (s *Server) handleUsageHistory(c *gin.Context) {
	days, hours := 30, 0
	if vs, ok := c.GetQueryArray("hours"); ok {
		if _, both := c.GetQueryArray("days"); both || len(vs) != 1 || vs[0] != "24" {
			usageHistoryFail(c, http.StatusBadRequest, "hours must be 24, without days")
			return
		}
		hours = 24
	}
	if vs, ok := c.GetQueryArray("days"); ok {
		switch {
		case len(vs) == 1 && vs[0] == "7":
			days = 7
		case len(vs) == 1 && vs[0] == "30":
			days = 30
		case len(vs) == 1 && vs[0] == "90":
			days = 90
		default:
			usageHistoryFail(c, http.StatusBadRequest, "days must be 7, 30 or 90")
			return
		}
	}
	req := &msg.MsgUsageHistoryRequest{Days: days}
	if hours > 0 {
		req = &msg.MsgUsageHistoryRequest{Hours: hours}
	}
	// The budgets come from the usage ledger, asked while the workspace scans,
	// so a ledger that does not answer never adds to the wait.
	budgets := make(chan []usageBudget, 1)
	go func() { budgets <- s.usageBudgets() }()
	reply, err := s.pub.Request(msg.T("ws", "inbox"), req, usageHistoryTimeout)
	if err != nil {
		usageHistoryFail(c, http.StatusBadGateway, "workspace unavailable: "+err.Error())
		return
	}
	r, ok := reply.(*msg.MsgUsageHistoryReply)
	if !ok {
		usageHistoryFail(c, http.StatusBadGateway, "unexpected reply type")
		return
	}
	if r.Error != "" || len(r.Scan) == 0 {
		e := r.Error
		if e == "" {
			e = "no usage history in the reply"
		}
		usageHistoryFail(c, http.StatusOK, e)
		return
	}
	body := gin.H{"version": 1, "ok": true, "scan": json.RawMessage(r.Scan)}
	if b := <-budgets; b != nil {
		body["budgets"] = b
	}
	c.JSON(http.StatusOK, body)
}
