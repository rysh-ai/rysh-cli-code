// SPDX-License-Identifier: Apache-2.0

package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	sharedmsg "github.com/rysh-ai/rysh-cli-shared/msg"
)

// TEAM-INSIGHTS cli part (sprint 0.2.30 row C, rysh-server out/team-insights-design.md "Wire"): pane-active
// seconds per day and merged PRs ride the usage batch under the same switch as the model days (governance on
// AND the admin's history setting on). A merged PR goes as the sha256 of its URL only, never the URL.

func activity(int) []sharedmsg.GatewayActivityDay {
	return []sharedmsg.GatewayActivityDay{{Date: "2026-12-04", ActiveSeconds: 3600}, {Date: "2026-12-05", ActiveSeconds: 120}}
}

var errPublish = errors.New("publish failed")

const prURL = "https://github.com/acme/app/pull/42"

func prHash() string {
	h := sha256.Sum256([]byte(prURL))
	return hex.EncodeToString(h[:])
}

func TestMergedPREventUploaded(t *testing.T) {
	c, _ := historyClient(t, http.StatusOK, `{"upload":true}`)
	c.SetHistorySource(twoDays)
	c.SetActivitySource(activity)
	c.PullHistorySetting(context.Background())
	var sent []*sharedmsg.MsgGatewayUsageBatch
	c.publish = func(b *sharedmsg.MsgGatewayUsageBatch) error { sent = append(sent, b); return nil }

	c.RecordMergedPR(prURL, time.Date(2026, 12, 5, 23, 30, 0, 0, time.FixedZone("x", 3*3600)))
	c.QueueHistory()
	c.Flush()
	if len(sent) != 1 {
		t.Fatalf("%d batches, want 1", len(sent))
	}
	b := sent[0]
	if want := []sharedmsg.GatewayMergedPR{{Date: "2026-12-05", URLHash: prHash()}}; !reflect.DeepEqual(b.MergedPRs, want) {
		t.Fatalf("merged_prs = %+v, want %+v (UTC day, URL hash only)", b.MergedPRs, want)
	}
	if !reflect.DeepEqual(b.ActivityDays, activity(0)) {
		t.Fatalf("activity_days = %+v", b.ActivityDays)
	}
	if raw := strings.Join([]string{b.MergedPRs[0].URLHash, b.MergedPRs[0].Date}, " "); strings.Contains(raw, "acme") {
		t.Fatal("the PR URL left the machine")
	}
	// Sent once: the next batch carries no PR.
	c.QueueHistory()
	c.Flush()
	if len(sent) != 2 || len(sent[1].MergedPRs) != 0 {
		t.Fatalf("second batch merged_prs = %+v", sent[len(sent)-1].MergedPRs)
	}
	// Not a URL: dropped.
	c.RecordMergedPR("not a url", time.Now())
	c.RecordMergedPR("", time.Now())
	c.QueueHistory()
	c.Flush()
	if len(sent[len(sent)-1].MergedPRs) != 0 {
		t.Fatalf("a non-URL was queued: %+v", sent[len(sent)-1].MergedPRs)
	}
}

func TestInsightsInputsOnlyUnderTheHistorySwitch(t *testing.T) {
	c, _ := historyClient(t, http.StatusOK, `{"upload":false}`)
	c.SetHistorySource(twoDays)
	c.SetActivitySource(activity)
	c.PullHistorySetting(context.Background())
	var sent []*sharedmsg.MsgGatewayUsageBatch
	c.publish = func(b *sharedmsg.MsgGatewayUsageBatch) error { sent = append(sent, b); return nil }
	c.RecordMergedPR(prURL, time.Now())
	c.QueueHistory()
	c.Flush()
	if len(sent) != 0 {
		t.Fatalf("history off, yet a batch went: %+v", sent[0])
	}
}

func TestInsightsInputsKeptWhenThePublishFails(t *testing.T) {
	c, _ := historyClient(t, http.StatusOK, `{"upload":true}`)
	c.SetActivitySource(activity)
	c.PullHistorySetting(context.Background())
	fail := true
	var sent []*sharedmsg.MsgGatewayUsageBatch
	c.publish = func(b *sharedmsg.MsgGatewayUsageBatch) error {
		if fail {
			return errPublish
		}
		sent = append(sent, b)
		return nil
	}
	c.RecordMergedPR(prURL, time.Date(2026, 12, 5, 1, 0, 0, 0, time.UTC))
	c.QueueHistory()
	c.Flush()
	fail = false
	c.Flush()
	if len(sent) != 1 || len(sent[0].MergedPRs) != 1 || len(sent[0].ActivityDays) != 2 {
		t.Fatalf("after a failed publish: %+v", sent)
	}
	// Bounded: at most MaxMergedPRsPerBatch per batch.
	for i := 0; i < sharedmsg.MaxMergedPRsPerBatch+5; i++ {
		c.RecordMergedPR(prURL+"0"+strings.Repeat("1", i), time.Now())
	}
	c.Flush()
	if n := len(sent[len(sent)-1].MergedPRs); n != sharedmsg.MaxMergedPRsPerBatch {
		t.Fatalf("%d merged PRs in one batch, want %d", n, sharedmsg.MaxMergedPRsPerBatch)
	}
}
