// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/usagehist"
)

// T3-6: the web and phone view's 24 h window is the rolling last 24 hours.
func TestUsageHistoryRequestTakesTheRolling24Hours(t *testing.T) {
	w, release, _ := usageHistoryRequestWorkspace(t, nil)
	close(release)
	inner := readUsageHistory
	var hours []int
	readUsageHistory = func(o usagehist.Options) (usagehist.Scan, error) {
		hours = append(hours, o.Hours)
		return inner(o)
	}
	got := make(chan *msg.MsgUsageHistoryReply, 1)
	w.handleUsageHistoryRequest(&msg.MsgUsageHistoryRequest{Hours: 24}, func(r *msg.MsgUsageHistoryReply) { got <- r })
	if r := waitUsageReply(t, got); r.Error != "" || len(hours) != 1 || hours[0] != 24 {
		t.Fatalf("reply %+v hours %v, want one 24 h read", r, hours)
	}
	got2 := make(chan *msg.MsgUsageHistoryReply, 1)
	w.handleUsageHistoryRequest(&msg.MsgUsageHistoryRequest{Hours: 5}, func(r *msg.MsgUsageHistoryReply) { got2 <- r })
	if r := waitUsageReply(t, got2); r.Error == "" {
		t.Fatalf("hours 5 accepted: %+v", r)
	}
}
