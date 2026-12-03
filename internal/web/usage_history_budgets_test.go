// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// answerUsageHistory serves the workspace's history reply on ws.inbox.
func answerUsageHistory(t *testing.T, nc *nats.Conn) {
	t.Helper()
	if _, err := nc.Subscribe(msg.T("ws", "inbox"), func(m *nats.Msg) {
		var env msg.NATSEnvelope
		if json.Unmarshal(m.Data, &env) != nil || env.TypeTag != msg.TagUsageHistoryRequest || env.ReplyTo == "" {
			return
		}
		payload, _ := json.Marshal(msg.MsgUsageHistoryReply{Scan: json.RawMessage(usageScanJSON)})
		out, _ := json.Marshal(msg.NATSEnvelope{TypeTag: msg.TagUsageHistoryReply, Payload: payload})
		_ = nc.Publish(env.ReplyTo, out)
	}); err != nil {
		t.Fatal(err)
	}
}

// T3-6b: the web/app usage view gets today's pane budgets beside the history:
// use against each ceiling, the pane name when the ledger knows it, and
// whether the proxy stops the pane now.
func TestUsageHistoryAPICarriesPaneBudgets(t *testing.T) {
	_, nc, r := newControlTestServer(t)
	answerUsageHistory(t, nc)
	if _, err := nc.Subscribe(msg.UsageInboxSubject(), func(m *nats.Msg) {
		var env msg.NATSEnvelope
		if json.Unmarshal(m.Data, &env) != nil || env.TypeTag != msg.TagUsageSnapshotRequest || env.ReplyTo == "" {
			return
		}
		snap := msg.MsgUsageSnapshotReply{
			Window: "today",
			ByPane: []msg.UsageAgg{{Key: "p-over", Label: "builder"}},
			Ceilings: []msg.UsageCeiling{
				{PaneID: "p-over", CeilingTokens: 1000, SpentTokens: 1200},
				{PaneID: "p-under", CeilingMicroUSD: 5_000_000, SpentMicroUSD: 1_000_000},
			},
		}
		payload, _ := json.Marshal(snap)
		out, _ := json.Marshal(msg.NATSEnvelope{TypeTag: msg.TagUsageSnapshotReply, Payload: payload})
		_ = nc.Publish(env.ReplyTo, out)
	}); err != nil {
		t.Fatal(err)
	}
	w := getUsageHistory(r, "?days=7")
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var body struct {
		OK      bool `json:"ok"`
		Budgets []struct {
			Pane            string `json:"pane"`
			Name            string `json:"name"`
			CeilingTokens   int64  `json:"ceiling_tokens"`
			SpentTokens     int64  `json:"spent_tokens"`
			CeilingMicroUSD int64  `json:"ceiling_micro_usd"`
			SpentMicroUSD   int64  `json:"spent_micro_usd"`
			Stopped         bool   `json:"stopped"`
		} `json:"budgets"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || !body.OK {
		t.Fatalf("body %s (%v)", w.Body.String(), err)
	}
	if len(body.Budgets) != 2 {
		t.Fatalf("budgets = %+v, want 2 rows:\n%s", body.Budgets, w.Body.String())
	}
	over, under := body.Budgets[0], body.Budgets[1]
	if over.Pane != "p-over" || over.Name != "builder" || over.CeilingTokens != 1000 || over.SpentTokens != 1200 || !over.Stopped {
		t.Errorf("over-ceiling row = %+v, want p-over builder 1200/1000 stopped", over)
	}
	if under.Pane != "p-under" || under.CeilingMicroUSD != 5_000_000 || under.SpentMicroUSD != 1_000_000 || under.Stopped {
		t.Errorf("under-ceiling row = %+v, want p-under $1/$5 not stopped", under)
	}
}

// A ledger that does not answer costs only the budgets: the history still
// comes back, without a budgets key.
func TestUsageHistoryAPIWithoutALedgerStillAnswers(t *testing.T) {
	_, nc, r := newControlTestServer(t) // its budgets wait is 200 ms
	answerUsageHistory(t, nc)
	w := getUsageHistory(r, "?days=7")
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if string(body["ok"]) != "true" || len(body["scan"]) == 0 {
		t.Fatalf("history lost without a ledger: %s", w.Body.String())
	}
	if _, has := body["budgets"]; has {
		t.Errorf("budgets present with no ledger answer: %s", w.Body.String())
	}
}
