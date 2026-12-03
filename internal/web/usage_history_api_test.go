// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// fakeUsageHistory answers MsgUsageHistoryRequest on ws.inbox and records the windows asked for.
func fakeUsageHistory(t *testing.T, nc *nats.Conn, reply func(days int) msg.MsgUsageHistoryReply) *[]int {
	t.Helper()
	var mu sync.Mutex
	var got []int
	_, err := nc.Subscribe(msg.T("ws", "inbox"), func(m *nats.Msg) {
		var env msg.NATSEnvelope
		if json.Unmarshal(m.Data, &env) != nil || env.TypeTag != msg.TagUsageHistoryRequest || env.ReplyTo == "" {
			return
		}
		var req msg.MsgUsageHistoryRequest
		_ = json.Unmarshal(env.Payload, &req)
		mu.Lock()
		got = append(got, req.Days)
		mu.Unlock()
		payload, _ := json.Marshal(reply(req.Days))
		out, _ := json.Marshal(msg.NATSEnvelope{TypeTag: msg.TagUsageHistoryReply, Payload: payload})
		_ = nc.Publish(env.ReplyTo, out)
	})
	if err != nil {
		t.Fatal(err)
	}
	return &got
}

const usageScanJSON = `{"from":"2026-11-16","to":"2026-11-22","rows":[{"day":"2026-11-21","harness":"claude","model":"claude-opus-4-8","workspace":"alpha","in_tokens":1000,"out_tokens":100,"cache_read":0,"cache_write":0,"replies":1,"list_cost_micro_usd":22500,"cost_known":true}],"files":2,"unreadable_lines":0,"long_lines":0}`

func getUsageHistory(r http.Handler, query string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/control/usage-history"+query, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestUsageHistoryAPIAnswersTheDaemonScan(t *testing.T) {
	_, nc, r := newControlTestServer(t)
	got := fakeUsageHistory(t, nc, func(int) msg.MsgUsageHistoryReply {
		return msg.MsgUsageHistoryReply{Scan: json.RawMessage(usageScanJSON)}
	})
	// Read-only: it answers without control mode, like /status.
	w := getUsageHistory(r, "?days=7")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d %s", w.Code, w.Body.String())
	}
	var body struct {
		Version int             `json:"version"`
		OK      bool            `json:"ok"`
		Error   string          `json:"error"`
		Scan    json.RawMessage `json:"scan"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Version != 1 || !body.OK || body.Error != "" || !strings.Contains(string(body.Scan), `"model":"claude-opus-4-8"`) {
		t.Errorf("body = %s", w.Body.String())
	}
	if len(*got) != 1 || (*got)[0] != 7 {
		t.Errorf("windows asked = %v, want [7]", *got)
	}
}

func TestUsageHistoryAPIDefaultsTo30Days(t *testing.T) {
	_, nc, r := newControlTestServer(t)
	got := fakeUsageHistory(t, nc, func(int) msg.MsgUsageHistoryReply {
		return msg.MsgUsageHistoryReply{Scan: json.RawMessage(usageScanJSON)}
	})
	if w := getUsageHistory(r, ""); w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	if len(*got) != 1 || (*got)[0] != 30 {
		t.Errorf("windows asked = %v, want [30]", *got)
	}
}

func TestUsageHistoryAPIRefusesOtherWindows(t *testing.T) {
	_, nc, r := newControlTestServer(t)
	got := fakeUsageHistory(t, nc, func(int) msg.MsgUsageHistoryReply { return msg.MsgUsageHistoryReply{} })
	for _, q := range []string{"?days=14", "?days=abc", "?days=7&days=30", "?days=-7", "?days=90x"} {
		w := getUsageHistory(r, q)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"ok":false`) {
			t.Errorf("%s: %d %s", q, w.Code, w.Body.String())
		}
	}
	if len(*got) != 0 {
		t.Errorf("a refused window reached the workspace: %v", *got)
	}
}

func TestUsageHistoryAPIPassesTheDaemonError(t *testing.T) {
	_, nc, r := newControlTestServer(t)
	fakeUsageHistory(t, nc, func(int) msg.MsgUsageHistoryReply {
		return msg.MsgUsageHistoryReply{Error: "usage history is already being read; try again shortly"}
	})
	w := getUsageHistory(r, "?days=30")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ok":false`) || !strings.Contains(w.Body.String(), "already being read") {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}

func TestUsageHistoryAPISaysWhenTheDaemonDoesNotAnswer(t *testing.T) {
	_, _, r := newControlTestServer(t)
	orig := usageHistoryTimeout
	usageHistoryTimeout = 200 * time.Millisecond
	t.Cleanup(func() { usageHistoryTimeout = orig })
	w := getUsageHistory(r, "?days=30")
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), `"ok":false`) {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}
