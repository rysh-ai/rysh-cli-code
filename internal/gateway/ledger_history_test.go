// SPDX-License-Identifier: Apache-2.0

package gateway

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	sharedmsg "github.com/rysh-ai/rysh-cli-shared/msg"

	"github.com/rysh-ai/rysh-cli-code/internal/usagehist"
)

// T-1 (design 096, security-lead 493 UH-5): usage history day totals ride the
// usage batch only while governance is on AND the workspace admin's history
// switch answers on. They carry harness, model, numbers and the day, never a
// workspace, path or text, and they are absolute day totals, so a resent day
// replaces the server's row instead of adding to it.

// historyStub answers the settings route; everything else goes to the usual
// upstream stub.
func historyClient(t *testing.T, status int, body string) (*LedgerClient, *[]string) {
	t.Helper()
	stub := newUpstreamStub(0)
	c := newClient(t, stub, "d-1")
	var paths []string
	c.httpDo = func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/gateway/usage/history/settings") {
			paths = append(paths, req.Method+" "+req.URL.Path+" key="+req.Header.Get("X-API-Key"))
			return jsonResponse(status, []byte(body), nil), nil
		}
		return stub.do(req)
	}
	return c, &paths
}

func twoDays(int) []sharedmsg.GatewayModelDay {
	return []sharedmsg.GatewayModelDay{
		{Date: "2026-08-05", Harness: "claude", Model: "claude-opus-5-5", Source: sharedmsg.ModelDaySourceHarness, In: 10, Replies: 1},
		{Date: "2026-08-06", Harness: "aider", Model: sharedmsg.ModelDayModelLedger, Source: sharedmsg.ModelDaySourceLedger, Out: 3, Replies: 1},
	}
}

func TestHistorySettingIsReadWithTheWorkspaceKey(t *testing.T) {
	c, paths := historyClient(t, http.StatusOK, `{"upload":true}`)
	if !c.PullHistorySetting(context.Background()) || !c.HistoryUploading() {
		t.Fatalf("upload true from the server must turn history upload on")
	}
	if len(*paths) != 1 || (*paths)[0] != "GET /api/workspaces/ws-1/gateway/usage/history/settings key=k" {
		t.Fatalf("settings calls = %v", *paths)
	}
}

func TestHistoryUploadIsOffUnlessTheAdminSaysOn(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{
		{http.StatusOK, `{"upload":false}`},
		{http.StatusNotFound, `{"error":"not found"}`}, // server flag off
		{http.StatusForbidden, `{"error":"x"}`},
		{http.StatusOK, `not json`},
	} {
		c, _ := historyClient(t, tc.status, tc.body)
		c.SetHistorySource(twoDays)
		if c.PullHistorySetting(context.Background()) || c.HistoryUploading() {
			t.Fatalf("%d %s: history upload on, want off", tc.status, tc.body)
		}
		var sent []*sharedmsg.MsgGatewayUsageBatch
		c.publish = func(b *sharedmsg.MsgGatewayUsageBatch) error { sent = append(sent, b); return nil }
		c.QueueHistory()
		c.Flush()
		if len(sent) != 0 {
			t.Fatalf("%d %s: a batch went out with history off: %+v", tc.status, tc.body, sent[0])
		}
	}
}

func TestHistoryRidesTheBatchAndAResendIsTheSameTotal(t *testing.T) {
	c, _ := historyClient(t, http.StatusOK, `{"upload":true}`)
	var asked []int
	c.SetHistorySource(func(days int) []sharedmsg.GatewayModelDay { asked = append(asked, days); return twoDays(days) })
	c.PullHistorySetting(context.Background())
	var sent []*sharedmsg.MsgGatewayUsageBatch
	c.publish = func(b *sharedmsg.MsgGatewayUsageBatch) error { sent = append(sent, b); return nil }

	c.QueueHistory()
	c.Flush() // no rollups pending: the history alone is a batch
	c.QueueHistory()
	c.Flush()
	if len(sent) != 2 {
		t.Fatalf("batches = %d, want 2", len(sent))
	}
	if !reflect.DeepEqual(sent[0].ModelDays, sent[1].ModelDays) || len(sent[0].ModelDays) != 2 {
		t.Fatalf("resent days differ (must be absolute totals): %+v vs %+v", sent[0].ModelDays, sent[1].ModelDays)
	}
	if len(asked) != 2 || asked[0] != historyFirstDays || asked[1] != historyNextDays {
		t.Fatalf("source asked for %v days, want [%d %d]", asked, historyFirstDays, historyNextDays)
	}
	c.Flush()
	if len(sent) != 2 {
		t.Fatalf("a flush with nothing queued sent a batch")
	}
}

func TestHistoryIsKeptWhenThePublishFails(t *testing.T) {
	c, _ := historyClient(t, http.StatusOK, `{"upload":true}`)
	c.SetHistorySource(twoDays)
	c.PullHistorySetting(context.Background())
	fail := true
	var sent []*sharedmsg.MsgGatewayUsageBatch
	c.publish = func(b *sharedmsg.MsgGatewayUsageBatch) error {
		if fail {
			return errNoPublisher
		}
		sent = append(sent, b)
		return nil
	}
	c.QueueHistory()
	c.Flush()
	fail = false
	c.Flush()
	if len(sent) != 1 || len(sent[0].ModelDays) != 2 {
		t.Fatalf("after a failed publish the days must go in the next batch: %+v", sent)
	}
}

func TestHistoryIsCappedPerBatchKeepingTheNewestDays(t *testing.T) {
	c, _ := historyClient(t, http.StatusOK, `{"upload":true}`)
	c.SetHistorySource(func(int) []sharedmsg.GatewayModelDay {
		var out []sharedmsg.GatewayModelDay
		for i := 0; i < MaxModelDaysPerBatch+10; i++ {
			d := "2026-08-05"
			if i >= 10 {
				d = "2026-08-06"
			}
			out = append(out, sharedmsg.GatewayModelDay{Date: d, Harness: "claude", Model: "m" + string(rune('a'+i%26)), Source: "harness"})
		}
		return out
	})
	c.PullHistorySetting(context.Background())
	var sent []*sharedmsg.MsgGatewayUsageBatch
	c.publish = func(b *sharedmsg.MsgGatewayUsageBatch) error { sent = append(sent, b); return nil }
	c.QueueHistory()
	c.Flush()
	if n := len(sent[0].ModelDays); n != MaxModelDaysPerBatch {
		t.Fatalf("model days = %d, want the cap %d", n, MaxModelDaysPerBatch)
	}
	for _, d := range sent[0].ModelDays {
		if d.Date != "2026-08-06" {
			t.Fatalf("cap dropped a newer day before an older one: %+v", d)
		}
	}
}

// ModelDaysFrom turns a joined scan into upload rows: workspace dropped (rows
// that differ only by workspace are summed), ledger rows as model "ledger" /
// source ledger, names outside the UH-2 set as "other", proxy-saw rows never.
func TestModelDaysFromDropsTheWorkspaceAndLabelsLedgerRows(t *testing.T) {
	scan := usagehist.Scan{
		Rows: []usagehist.Row{
			{Day: "2026-08-06", Harness: "claude", Model: "claude-opus-5-5", Workspace: "/secret/a", In: 1, Out: 2, CacheRead: 3, CacheWrite: 4, Replies: 1, CostMicroUSD: 10},
			{Day: "2026-08-06", Harness: "claude", Model: "claude-opus-5-5", Workspace: "/secret/b", In: 1, Replies: 1, CostMicroUSD: 5},
			{Day: "2026-08-06", Harness: "aider", Model: usagehist.LedgerModel, Workspace: "/secret/a", Out: 9, Replies: 2},
			{Day: "2026-08-06", Harness: "claude", Model: "bad model\nname", Workspace: "/secret/a", In: 1, Replies: 1},
		},
		ProxySaw: []usagehist.Row{{Day: "2026-08-06", Harness: "claude", Model: usagehist.LedgerModel, In: 99}},
	}
	got := ModelDaysFrom(scan)
	want := []sharedmsg.GatewayModelDay{
		{Date: "2026-08-06", Harness: "aider", Model: sharedmsg.ModelDayModelLedger, Source: sharedmsg.ModelDaySourceLedger, Out: 9, Replies: 2},
		{Date: "2026-08-06", Harness: "claude", Model: "claude-opus-5-5", Source: sharedmsg.ModelDaySourceHarness, In: 2, Out: 2, CacheRead: 3, CacheWrite: 4, Replies: 2, CostMicroUSD: 15},
		{Date: "2026-08-06", Harness: "claude", Model: "other", Source: sharedmsg.ModelDaySourceHarness, In: 1, Replies: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ModelDaysFrom =\n%+v\nwant\n%+v", got, want)
	}
	for _, d := range got {
		if strings.Contains(d.Harness+d.Model+d.Source, "secret") {
			t.Fatalf("a path leaked: %+v", d)
		}
	}
}
