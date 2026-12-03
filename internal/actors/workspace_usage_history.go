// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync/atomic"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/usagehist"
)

// MsgUsageHistoryRequest (design 096 H-4): the usage-history rows for the web
// and phone views, read as ##cost history reads them. A scan takes seconds,
// so it runs off the workspace mailbox, and one runs at a time: a page that
// asks again while one is reading is told so rather than starting another.

var usageHistoryBusy atomic.Bool

// usageHistoryReadFailed is the one message a failed scan gives the viewer.
const usageHistoryReadFailed = "reading this machine's usage records failed; run rysh usage history in a terminal on it for the reason"

func (w *WorkspaceActor) handleUsageHistoryRequest(req *msg.MsgUsageHistoryRequest, reply func(*msg.MsgUsageHistoryReply)) {
	ledgerDays := req.Days
	switch {
	case req.Hours == 24:
		ledgerDays = 2 // the ledger keeps whole UTC days: today and yesterday cover 24 h
	case req.Hours != 0:
		reply(&msg.MsgUsageHistoryReply{Error: fmt.Sprintf("hours must be 24, not %d", req.Hours)})
		return
	case req.Days == 7 || req.Days == 30 || req.Days == 90:
	default:
		reply(&msg.MsgUsageHistoryReply{Error: fmt.Sprintf("days must be 7, 30 or 90, not %d", req.Days)})
		return
	}
	if !usageHistoryBusy.CompareAndSwap(false, true) {
		reply(&msg.MsgUsageHistoryReply{Error: "usage history is already being read; try again shortly"})
		return
	}
	pub, opts, workspace := w.pub, usageHistoryOptions(), w.sessionWorkspace()
	opts.Days, opts.Hours = req.Days, req.Hours
	go func() {
		defer usageHistoryBusy.Store(false)
		scan, err := readUsageHistory(opts)
		if err != nil {
			// UH-1 (ledger 560): the error can name a full path, and the
			// viewer may be on a phone; the reason stays in the daemon log.
			slog.Info("usage history: reading the records failed", "err", err)
			reply(&msg.MsgUsageHistoryReply{Error: usageHistoryReadFailed})
			return
		}
		data, err := json.Marshal(shortUsagePaths(usagehist.Join(scan, readLedgerDays(pub, ledgerDays), workspace)))
		if err != nil {
			slog.Info("usage history: encoding the scan failed", "err", err)
			reply(&msg.MsgUsageHistoryReply{Error: usageHistoryReadFailed})
			return
		}
		reply(&msg.MsgUsageHistoryReply{Scan: data})
	}()
}

// shortUsagePaths keeps the last path element of every workspace and skipped
// file: the reply goes to the web server, whose viewers may be on a phone.
func shortUsagePaths(s usagehist.Scan) usagehist.Scan {
	short := func(rows []usagehist.Row) []usagehist.Row {
		out := make([]usagehist.Row, len(rows))
		for i, r := range rows {
			if r.Workspace != "" {
				r.Workspace = filepath.Base(r.Workspace)
			}
			out[i] = r
		}
		return out
	}
	s.Rows, s.ProxySaw = short(s.Rows), short(s.ProxySaw)
	skipped := make([]string, len(s.SkippedFiles))
	for i, p := range s.SkippedFiles {
		skipped[i] = filepath.Base(p)
	}
	s.SkippedFiles = skipped
	return s
}
