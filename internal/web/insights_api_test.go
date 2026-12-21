// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// TEAM-INSIGHTS manager page: the route asks the workspace over the bus (the
// daemon holds the upstream key) and passes the upstream status and body back
// unchanged; 503 with no upstream, 502 when the call failed.

func fakeInsights(t *testing.T, nc *nats.Conn, reply msg.MsgInsightsReply) func() []int {
	t.Helper()
	var mu sync.Mutex
	var weeks []int
	_, err := nc.Subscribe(msg.T("ws", "inbox"), func(m *nats.Msg) {
		var env msg.NATSEnvelope
		if json.Unmarshal(m.Data, &env) != nil || env.TypeTag != msg.TagInsightsRequest || env.ReplyTo == "" {
			return
		}
		var req msg.MsgInsightsRequest
		_ = json.Unmarshal(env.Payload, &req)
		mu.Lock()
		weeks = append(weeks, req.Weeks)
		mu.Unlock()
		payload, _ := json.Marshal(reply)
		out, _ := json.Marshal(msg.NATSEnvelope{TypeTag: msg.TagInsightsReply, Payload: payload})
		_ = nc.Publish(env.ReplyTo, out)
	})
	if err != nil {
		t.Fatal(err)
	}
	return func() []int {
		mu.Lock()
		defer mu.Unlock()
		return append([]int(nil), weeks...)
	}
}

func getInsights(r http.Handler, query string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/control/insights"+query, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestInsightsRouteNeedsControlMode(t *testing.T) {
	_, nc, r := newControlTestServer(t)
	asked := fakeInsights(t, nc, msg.MsgInsightsReply{Status: http.StatusOK, Body: json.RawMessage(`{"weeks":[]}`)})
	if w := getInsights(r, "?weeks=2"); w.Code != http.StatusForbidden {
		t.Fatalf("control off: %d %s, want 403", w.Code, w.Body.String())
	}
	if len(asked()) != 0 {
		t.Fatal("control off still asked the workspace")
	}
}

func TestInsightsRoutePassesUpstreamStatusAndBody(t *testing.T) {
	s, nc, r := newControlTestServer(t)
	s.SetControl(true)
	asked := fakeInsights(t, nc, msg.MsgInsightsReply{Status: http.StatusForbidden, Body: json.RawMessage(`{"error":"admin only"}`)})
	w := getInsights(r, "")
	if w.Code != http.StatusForbidden || w.Body.String() != `{"error":"admin only"}` {
		t.Fatalf("403 pass-through: %d %s", w.Code, w.Body.String())
	}
	if w = getInsights(r, "?weeks=6"); w.Code != http.StatusForbidden {
		t.Fatalf("weeks=6: %d", w.Code)
	}
	if got := asked(); len(got) != 2 || got[0] != 2 || got[1] != 6 {
		t.Fatalf("weeks asked = %v, want [2 6] (default 2)", got)
	}
}

func TestInsightsRouteAnswersOK(t *testing.T) {
	s, nc, r := newControlTestServer(t)
	s.SetControl(true)
	body := `{"weeks":["2026-11-30"],"basis":"estimates","members":[],"total":{"weeks":[]}}`
	fakeInsights(t, nc, msg.MsgInsightsReply{Status: http.StatusOK, Body: json.RawMessage(body)})
	w := getInsights(r, "?weeks=1")
	if w.Code != http.StatusOK || w.Body.String() != body {
		t.Fatalf("200: %d %s", w.Code, w.Body.String())
	}
}

func TestInsightsRouteNoUpstreamAndFailures(t *testing.T) {
	for name, c := range map[string]struct {
		reply msg.MsgInsightsReply
		code  int
	}{
		"no upstream": {msg.MsgInsightsReply{NoUpstream: true, Error: "no upstream"}, http.StatusServiceUnavailable},
		"failed":      {msg.MsgInsightsReply{Error: "upstream unreachable"}, http.StatusBadGateway},
		"no status":   {msg.MsgInsightsReply{}, http.StatusBadGateway},
	} {
		s, nc, r := newControlTestServer(t)
		s.SetControl(true)
		fakeInsights(t, nc, c.reply)
		w := getInsights(r, "?weeks=2")
		var e struct {
			Error string `json:"error"`
		}
		if w.Code != c.code || json.Unmarshal(w.Body.Bytes(), &e) != nil || e.Error == "" {
			t.Errorf("%s: %d %s, want %d with an error", name, w.Code, w.Body.String(), c.code)
		}
	}
}

func TestInsightsRouteRefusesBadWeeks(t *testing.T) {
	s, nc, r := newControlTestServer(t)
	s.SetControl(true)
	asked := fakeInsights(t, nc, msg.MsgInsightsReply{Status: http.StatusOK, Body: json.RawMessage(`{}`)})
	for _, q := range []string{"?weeks=0", "?weeks=13", "?weeks=two", "?weeks=2&weeks=3"} {
		if w := getInsights(r, q); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", q, w.Code)
		}
	}
	if len(asked()) != 0 {
		t.Fatal("a bad weeks value reached the workspace")
	}
}
