// SPDX-License-Identifier: Apache-2.0

package web

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// insights_api.go — TEAM-INSIGHTS manager page (rysh-cli-app, sprint 0.2.30 row C):
//
//	GET /api/control/insights?weeks=1..12   (control mode only; default 2)
//
// The web server holds no upstream key: it asks the workspace over the bus and
// the daemon's ledger reads the upstream GET /api/workspaces/<ws>/insights. The
// upstream status and JSON body come back unchanged (its 403 below admin, its
// 404 with history off); 503 when there is no upstream, 502 when the call failed.

// insightsWait is the bus wait; the daemon's own upstream timeout is shorter.
var insightsWait = 25 * time.Second

func insightsFail(c *gin.Context, code int, e string) {
	c.JSON(code, gin.H{"error": e})
}

func (s *Server) handleInsights(c *gin.Context) {
	weeks := 2
	if vs, ok := c.GetQueryArray("weeks"); ok {
		n, err := strconv.Atoi(vs[0])
		if len(vs) != 1 || err != nil || n < 1 || n > 12 {
			insightsFail(c, http.StatusBadRequest, "weeks must be 1 to 12")
			return
		}
		weeks = n
	}
	reply, err := s.pub.Request(msg.T("ws", "inbox"), &msg.MsgInsightsRequest{Weeks: weeks}, insightsWait)
	if err != nil {
		insightsFail(c, http.StatusBadGateway, "workspace unavailable")
		return
	}
	r, ok := reply.(*msg.MsgInsightsReply)
	switch {
	case !ok:
		insightsFail(c, http.StatusBadGateway, "unexpected reply type")
	case r.NoUpstream:
		insightsFail(c, http.StatusServiceUnavailable, nonEmpty(r.Error, "no workspace server"))
	case r.Error != "" || r.Status == 0 || len(r.Body) == 0:
		insightsFail(c, http.StatusBadGateway, nonEmpty(r.Error, "no answer from the workspace server"))
	default:
		c.Data(r.Status, "application/json; charset=utf-8", r.Body)
	}
}

func nonEmpty(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}
