// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"testing"
	"time"
)

// TL: pane_timeline rides the socket like the review reads: answered to the
// asking client with its request_id, never broadcast; read-only, so it is
// served with control mode off too.
func TestPaneTimelineAnswersTheAsker(t *testing.T) {
	s := &Server{hub: newHub()}
	var got json.RawMessage
	s.SetTimeline(func(data json.RawMessage) (any, string, string) {
		got = data
		return map[string]any{"source": "claude", "events": []any{map[string]any{"id": "e1", "kind": "prompt"}}, "next_since": 7}, "", ""
	})
	c := &wsClient{send: make(chan []byte, 4)}
	s.handleClientCommand(c, "pane_timeline", json.RawMessage(`{"request_id":"r1","pane_id":"p1","since":5,"limit":10}`))
	typ, d := reviewReply(t, c)
	if typ != "pane_timeline" || d["request_id"] != "r1" || d["pane_id"] != "p1" || d["source"] != "claude" || d["next_since"] != float64(7) {
		t.Fatalf("reply = %s %v", typ, d)
	}
	if evs, _ := d["events"].([]any); len(evs) != 1 {
		t.Errorf("events = %v", d["events"])
	}
	var p struct {
		Since int64 `json:"since"`
		Limit int   `json:"limit"`
	}
	if json.Unmarshal(got, &p) != nil || p.Since != 5 || p.Limit != 10 {
		t.Errorf("the implementation got %s", got)
	}
	if len(s.hub.broadcast) != 0 {
		t.Error("a timeline read went through the hub; it must reach the asking client only")
	}
	if s.ControlEnabled() {
		t.Fatal("test assumes control mode off")
	}

	s.SetTimeline(func(json.RawMessage) (any, string, string) { return nil, "pane_gone", "no such pane" })
	s.handleClientCommand(c, "pane_timeline", json.RawMessage(`{"request_id":"r2","pane_id":"p9"}`))
	if _, d = reviewReply(t, c); d["error"] != "pane_gone" || d["request_id"] != "r2" || d["events"] != nil {
		t.Errorf("error reply = %v", d)
	}
}

func TestPaneTimelineWithoutAnImplementationOrRequestID(t *testing.T) {
	s := &Server{hub: newHub()}
	c := &wsClient{send: make(chan []byte, 2)}
	s.handleClientCommand(c, "pane_timeline", json.RawMessage(`{"request_id":"r1","pane_id":"p1"}`))
	if _, d := reviewReply(t, c); d["error"] != "disabled" {
		t.Errorf("reply = %v", d)
	}
	s.SetTimeline(func(json.RawMessage) (any, string, string) { return map[string]any{}, "", "" })
	s.handleClientCommand(c, "pane_timeline", json.RawMessage(`{"pane_id":"p1"}`))
	select {
	case raw := <-c.send:
		t.Fatalf("answered a request with no request_id: %s", raw)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestTimelineChangedCarriesThePaneIDOnly(t *testing.T) {
	s := &Server{hub: newHub()}
	s.NotifyTimelineChanged("p7")
	select {
	case m := <-s.hub.broadcast:
		if string(m.data) != `{"data":{"pane_id":"p7"},"type":"timeline_changed"}` || m.to != nil {
			t.Errorf("event = %s (to every client: %v)", m.data, m.to == nil)
		}
	case <-time.After(time.Second):
		t.Fatal("no timeline_changed broadcast")
	}
}
