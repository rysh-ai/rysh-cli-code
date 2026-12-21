// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// WEB-FULL b2 (sprint 0.2.30): the relay page lists the session's panes and types into them. Two calls join the
// allow-list, both behind the server's checks (the registrant's own session share; a write only with the take held
// by the page's own fresh sign-in):
//   - GET /api/layout: the session's layout, structural only (no output, no histories), without mirror tabs.
//   - ws submit_input: one line typed into one of this session's own panes (never a mirror of another share's), in
//     a mode the pane box offers, capped, audited without its text.

// layoutResponder answers ws.snapshot with tabs and keeps what was asked.
type layoutResponder struct {
	asked chan msg.MsgGetWorkspaceSnapshot
}

func serveLayout(t *testing.T, nc *nats.Conn, tabs []domain.TabSnapshot) *layoutResponder {
	t.Helper()
	r := &layoutResponder{asked: make(chan msg.MsgGetWorkspaceSnapshot, 16)}
	sub, err := nc.Subscribe(msg.T("ws", "snapshot"), func(m *nats.Msg) {
		var env msg.NATSEnvelope
		if json.Unmarshal(m.Data, &env) != nil {
			return
		}
		var q msg.MsgGetWorkspaceSnapshot
		_ = json.Unmarshal(env.Payload, &q)
		r.asked <- q
		snap := domain.WorkspaceSnapshot{Tabs: tabs, ActiveTabID: tabs[0].ID, ActivePaneID: "p1"}
		data, _ := json.Marshal(&msg.MsgWorkspaceSnapshotReply{Snapshot: snap})
		out, _ := json.Marshal(msg.NATSEnvelope{TypeTag: msg.TagWorkspaceSnapshotReply, Payload: data})
		_ = nc.Publish(env.ReplyTo, out)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	return r
}

func relayTab(id string, panes ...string) domain.TabSnapshot {
	ps := make([]domain.PaneSnapshot, 0, len(panes))
	for _, p := range panes {
		ps = append(ps, domain.PaneSnapshot{ID: p})
	}
	return domain.TabSnapshot{ID: id, Title: id, Lanes: []domain.LaneSnapshot{{ID: id + "-l", PaneGroups: []domain.PaneGroupSnapshot{{ID: id + "-g", Panes: ps}}}}}
}

func TestRelayAPILayoutRead(t *testing.T) {
	h := newRelayHarness(t)
	owner := RelayCaller{Sender: "user-1", Registrant: "user-1", ShareID: "share-1"}
	lr := serveLayout(t, h.nc, []domain.TabSnapshot{relayTab("t1", "p1", "p2"), relayTab("mirror:share-9", "mirror:share-9:p9"), relayTab("t2", "p3")})

	got := h.serve(t, owner, RelayRequest{ID: "l1", Kind: "http", Method: "GET", Path: "/api/layout"})
	if got.Status != http.StatusOK || got.Error != "" {
		t.Fatalf("GET /api/layout over relay = %d %q, want 200", got.Status, got.Error)
	}
	select {
	case q := <-lr.asked:
		if !q.LayoutOnly || !q.NoHistories {
			t.Errorf("layout asked the daemon %+v, want LayoutOnly and NoHistories", q)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the layout read never asked the daemon")
	}
	var snap domain.WorkspaceSnapshot
	if err := json.Unmarshal(got.Body, &snap); err != nil {
		t.Fatalf("layout body: %v (%.200s)", err, got.Body)
	}
	var ids []string
	for _, tab := range snap.Tabs {
		ids = append(ids, tab.ID)
	}
	if strings.Join(ids, ",") != "t1,t2" {
		t.Errorf("layout tabs = %v, want t1,t2 (no mirror tab)", ids)
	}
	if strings.Contains(string(got.Body), "mirror:") {
		t.Errorf("the layout names a mirror: %.300s", got.Body)
	}
	if snap.ActiveTabID != "t1" {
		t.Errorf("active tab = %q, want t1", snap.ActiveTabID)
	}
	if got := h.serve(t, owner, RelayRequest{ID: "l2", Kind: "http", Method: "POST", Path: "/api/layout"}); got.Status != http.StatusNotImplemented {
		t.Errorf("POST /api/layout over relay = %d, want 501", got.Status)
	}
}

func TestRelayAPISubmitInput(t *testing.T) {
	h := newRelayHarness(t)
	owner := RelayCaller{Sender: "user-1", Registrant: "user-1", ShareID: "share-1"}
	serveLayout(t, h.nc, []domain.TabSnapshot{relayTab("t1", "p1"), relayTab("mirror:share-9", "mirror:share-9:p9")})
	inbox, err := h.nc.SubscribeSync(msg.T("ws", "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	input := func(id string, fields map[string]any) RelayRequest {
		data, _ := json.Marshal(fields)
		return RelayRequest{ID: id, Kind: "ws", Action: "submit_input", Data: data}
	}

	refused := map[string]struct {
		req  RelayRequest
		want int
	}{
		"no pane":              {input("n1", map[string]any{"mode": "shell", "text": "ls"}), http.StatusBadRequest},
		"an unknown pane":      {input("n2", map[string]any{"pane_id": "p404", "mode": "shell", "text": "ls"}), http.StatusNotFound},
		"a mirror pane":        {input("n3", map[string]any{"pane_id": "mirror:share-9:p9", "mode": "shell", "text": "ls"}), http.StatusNotFound},
		"the pipeline mode":    {input("n4", map[string]any{"pane_id": "p1", "mode": "pipeline", "text": "ls"}), http.StatusBadRequest},
		"an unknown mode":      {input("n5", map[string]any{"pane_id": "p1", "mode": "root", "text": "ls"}), http.StatusBadRequest},
		"no text":              {input("n6", map[string]any{"pane_id": "p1", "mode": "shell", "text": ""}), http.StatusBadRequest},
		"a NUL in the text":    {input("n7", map[string]any{"pane_id": "p1", "mode": "shell", "text": "ls\x00rm"}), http.StatusBadRequest},
		"text over 16 KiB":     {input("n8", map[string]any{"pane_id": "p1", "mode": "shell", "text": strings.Repeat("x", 16<<10+1)}), http.StatusRequestEntityTooLarge},
		"data that is no JSON": {RelayRequest{ID: "n9", Kind: "ws", Action: "submit_input", Data: json.RawMessage(`"ls"`)}, http.StatusBadRequest},
	}
	for name, c := range refused {
		if got := h.serve(t, owner, c.req); got.Status != c.want || got.ID != c.req.ID {
			t.Errorf("submit_input with %s = %d %q (id %q), want %d", name, got.Status, got.Error, got.ID, c.want)
		}
	}
	if m, err := inbox.NextMsg(300 * time.Millisecond); err == nil {
		t.Fatalf("a refused input reached ws.inbox: %s", m.Data)
	}

	for i, mode := range []string{"shell", "ai", "chat", "rysh"} {
		id := "ok" + mode
		got := h.serve(t, owner, input(id, map[string]any{"pane_id": "p1", "mode": mode, "text": relayMarker + "-" + mode, "sender": "someone-else"}))
		if got.Status != http.StatusOK || got.ID != id {
			t.Errorf("submit_input in %s = %d %q, want 200", mode, got.Status, got.Error)
			continue
		}
		m, err := inbox.NextMsg(2 * time.Second)
		if err != nil {
			t.Fatalf("input %d never reached ws.inbox: %v", i, err)
		}
		var env msg.NATSEnvelope
		if err := json.Unmarshal(m.Data, &env); err != nil {
			t.Fatal(err)
		}
		var sent msg.MsgSubmitInput
		if err := json.Unmarshal(env.Payload, &sent); err != nil {
			t.Fatalf("ws.inbox payload: %v", err)
		}
		if sent.PaneID != "p1" || sent.Mode != mode || sent.Text != relayMarker+"-"+mode {
			t.Errorf("ws.inbox got %+v, want pane p1, mode %s and the typed text", sent, mode)
		}
	}
	// Every call is one audit line, and none carries the typed text (h.audit checks the marker).
	if n := len(h.audit(t)); n != len(refused)+4 {
		t.Errorf("audit lines = %d, want %d", n, len(refused)+4)
	}

	// Only the registrant types.
	other := RelayCaller{Sender: "user-2", Registrant: "user-1", ShareID: "share-1"}
	if got := h.serve(t, other, input("x1", map[string]any{"pane_id": "p1", "mode": "shell", "text": "ls"})); got.Status != http.StatusForbidden {
		t.Errorf("submit_input from another user = %d, want 403", got.Status)
	}
	if m, err := inbox.NextMsg(300 * time.Millisecond); err == nil {
		t.Errorf("another user's input reached ws.inbox: %s", m.Data)
	}
}
