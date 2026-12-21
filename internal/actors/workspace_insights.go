// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/gateway"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// workspace_insights.go — TEAM-INSIGHTS manager page: the web server's
// /api/control/insights asks here; the ledger reads the upstream with this
// daemon's key (gateway/ledger_insights_fetch.go) off the actor goroutine.

// insightsTimeout bounds the upstream read; the web side waits a little longer.
var insightsTimeout = 20 * time.Second

func (w *WorkspaceActor) handleInsightsRequest(req *msg.MsgInsightsRequest, reply func(*msg.MsgInsightsReply)) {
	lc, weeks := w.ledger, req.Weeks
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), insightsTimeout)
		defer cancel()
		reply(insightsReply(ctx, lc, weeks))
	}()
}

// insightsReply makes the manager page's upstream read. The reason a call
// failed stays in the daemon log; the page gets a fixed sentence.
func insightsReply(ctx context.Context, lc *gateway.LedgerClient, weeks int) *msg.MsgInsightsReply {
	status, body, err := lc.FetchInsights(ctx, weeks)
	switch {
	case errors.Is(err, gateway.ErrNoUpstream):
		return &msg.MsgInsightsReply{NoUpstream: true, Error: "team insights need a workspace server with governance on"}
	case err != nil:
		slog.Info("team insights: the upstream read failed", "err", err)
		return &msg.MsgInsightsReply{Error: "the workspace server could not be read"}
	}
	return &msg.MsgInsightsReply{Status: status, Body: body}
}
