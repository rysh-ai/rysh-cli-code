// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

func TestUsageHistoryAPITakesHours24(t *testing.T) {
	_, nc, r := newControlTestServer(t)
	var mu sync.Mutex
	var reqs []msg.MsgUsageHistoryRequest
	if _, err := nc.Subscribe(msg.T("ws", "inbox"), func(m *nats.Msg) {
		var env msg.NATSEnvelope
		if json.Unmarshal(m.Data, &env) != nil || env.TypeTag != msg.TagUsageHistoryRequest || env.ReplyTo == "" {
			return
		}
		var req msg.MsgUsageHistoryRequest
		_ = json.Unmarshal(env.Payload, &req)
		mu.Lock()
		reqs = append(reqs, req)
		mu.Unlock()
		payload, _ := json.Marshal(msg.MsgUsageHistoryReply{Scan: json.RawMessage(usageScanJSON)})
		out, _ := json.Marshal(msg.NATSEnvelope{TypeTag: msg.TagUsageHistoryReply, Payload: payload})
		_ = nc.Publish(env.ReplyTo, out)
	}); err != nil {
		t.Fatal(err)
	}
	if w := getUsageHistory(r, "?hours=24"); w.Code != http.StatusOK {
		t.Fatalf("hours=24: %d %s", w.Code, w.Body.String())
	}
	for _, q := range []string{"?hours=5", "?hours=24&days=7", "?hours=24&hours=24"} {
		if w := getUsageHistory(r, q); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", q, w.Code, w.Body.String())
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reqs) != 1 || reqs[0].Hours != 24 {
		t.Fatalf("requests = %+v, want one with hours 24", reqs)
	}
}
