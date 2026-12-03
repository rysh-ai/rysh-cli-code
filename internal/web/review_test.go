// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// G3a: the diff-review reads ride the existing socket like clipboard_copy —
// answered to the asking client with its request_id, never broadcast — and
// comments_changed carries the pane id only.

func reviewReply(t *testing.T, c *wsClient) (string, map[string]any) {
	t.Helper()
	select {
	case raw := <-c.send:
		var env struct {
			Type string         `json:"type"`
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatal(err)
		}
		return env.Type, env.Data
	case <-time.After(5 * time.Second):
		t.Fatal("no review reply")
		return "", nil
	}
}

func TestReviewReadsAnswerTheAskerWithItsRequestID(t *testing.T) {
	s := &Server{hub: newHub()}
	var gotOp string
	s.SetReview(func(op string, data json.RawMessage) (any, string, string) {
		gotOp = op
		switch op {
		case "diff_files":
			return map[string]any{"repo": "rysh-cli", "files": []any{map[string]any{"path": "a.go", "status": "M"}}}, "", ""
		case "comment_list":
			return []map[string]any{{"id": "c1", "body": "why?"}}, "", ""
		}
		return nil, "stale", "the worktree changed"
	})

	c := &wsClient{send: make(chan []byte, 4)}
	s.handleReview(c, "diff_files", json.RawMessage(`{"request_id":"r1","pane_id":"p1"}`))
	typ, d := reviewReply(t, c)
	if typ != "diff_files" || d["request_id"] != "r1" || d["pane_id"] != "p1" || d["repo"] != "rysh-cli" || gotOp != "diff_files" {
		t.Errorf("diff_files reply = %s %v", typ, d)
	}
	if len(s.hub.broadcast) != 0 {
		t.Error("a review read went through the hub; it must reach the asking client only")
	}

	s.handleReview(c, "comment_list", json.RawMessage(`{"request_id":"r2","pane_id":"p1"}`))
	if _, d = reviewReply(t, c); d["request_id"] != "r2" || len(d["comments"].([]any)) != 1 {
		t.Errorf("comment_list reply = %v", d)
	}

	s.handleReview(c, "diff_file", json.RawMessage(`{"request_id":"r3","pane_id":"p1","path":"a.go"}`))
	if _, d = reviewReply(t, c); d["error"] != "stale" || d["path"] != "a.go" {
		t.Errorf("error reply = %v", d)
	}
}

func TestReviewWithoutAnImplementationSaysDisabled(t *testing.T) {
	s := &Server{hub: newHub()}
	c := &wsClient{send: make(chan []byte, 2)}
	s.handleReview(c, "diff_files", json.RawMessage(`{"request_id":"r1","pane_id":"p1"}`))
	if _, d := reviewReply(t, c); d["error"] != "disabled" {
		t.Errorf("reply = %v", d)
	}
}

func TestReviewWithoutRequestIDIsUnanswerable(t *testing.T) {
	s := &Server{hub: newHub()}
	s.SetReview(func(string, json.RawMessage) (any, string, string) { return map[string]any{}, "", "" })
	c := &wsClient{send: make(chan []byte, 2)}
	s.handleReview(c, "diff_files", json.RawMessage(`{"pane_id":"p1"}`))
	select {
	case raw := <-c.send:
		t.Fatalf("answered a request with no request_id: %s", raw)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestCommentsChangedCarriesThePaneIDOnly(t *testing.T) {
	s := &Server{hub: newHub()}
	s.NotifyCommentsChanged("p1")
	select {
	case m := <-s.hub.broadcast:
		if !strings.Contains(string(m.data), `"comments_changed"`) || !strings.Contains(string(m.data), `"pane_id":"p1"`) {
			t.Errorf("event = %s", m.data)
		}
		var env struct {
			Data map[string]any `json:"data"`
		}
		_ = json.Unmarshal(m.data, &env)
		if len(env.Data) != 1 {
			t.Errorf("event carries more than the pane id: %v", env.Data)
		}
	default:
		t.Fatal("no comments_changed event")
	}
}

func TestDiffChangedCarriesThePaneIDOnly(t *testing.T) {
	s := &Server{hub: newHub()}
	s.NotifyDiffChanged("p1")
	select {
	case m := <-s.hub.broadcast:
		var env struct {
			Type string         `json:"type"`
			Data map[string]any `json:"data"`
		}
		_ = json.Unmarshal(m.data, &env)
		if env.Type != "diff_changed" || env.Data["pane_id"] != "p1" {
			t.Errorf("event = %s", m.data)
		}
		if len(env.Data) != 1 {
			t.Errorf("event carries more than the pane id (never the diff): %v", env.Data)
		}
	default:
		t.Fatal("no diff_changed event")
	}
}

// Second-reader review 5: every review request runs on its own goroutine, so
// one client may not pile up unbounded git work; over the cap it is told
// "busy" at once.
func TestReviewRequestsAreBoundedPerClient(t *testing.T) {
	block := make(chan struct{})
	s := &Server{hub: newHub()}
	s.SetReview(func(string, json.RawMessage) (any, string, string) {
		<-block
		return map[string]any{}, "", ""
	})
	c := &wsClient{send: make(chan []byte, 32)}
	for i := 0; i < reviewMaxInFlight+2; i++ {
		s.handleReview(c, "diff_files", json.RawMessage(fmt.Sprintf(`{"request_id":"r%d","pane_id":"p"}`, i)))
	}
	for i := 0; i < 2; i++ {
		select {
		case raw := <-c.send:
			if !strings.Contains(string(raw), `"error":"busy"`) {
				t.Fatalf("over-cap reply = %s", raw)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("requests over the per-client cap were not refused at once")
		}
	}
	close(block)
	for i := 0; i < reviewMaxInFlight; i++ {
		select {
		case raw := <-c.send:
			if strings.Contains(string(raw), `"busy"`) {
				t.Fatalf("an in-cap request was refused: %s", raw)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("an in-cap request never answered")
		}
	}
}

// G3B-1 (security-lead ledger 375): in the read-only viewer mode (control
// off) a web client may read a review and ask for an approve plan, but may not
// write: no comment change, no turn sent to the agent, no commit, push or PR
// with the owner's token. Writes are refused without reaching the review
// implementation, like pairing_approve; with control on they go through.
func TestReviewWritesNeedControlMode(t *testing.T) {
	writes := []string{"comment_add", "comment_state", "comment_delete", "review_send", "review_approve"}
	opens := []string{"diff_files", "diff_file", "comment_list", "review_plan"}
	for _, control := range []bool{false, true} {
		s := &Server{hub: newHub(), logger: slog.Default()}
		s.SetControl(control)
		var got []string
		s.SetReview(func(op string, _ json.RawMessage) (any, string, string) {
			got = append(got, op)
			return map[string]any{}, "", ""
		})
		c := &wsClient{send: make(chan []byte, 2)}
		for _, op := range append(append([]string{}, writes...), opens...) {
			got = nil
			s.handleReview(c, op, json.RawMessage(`{"request_id":"r1","pane_id":"p1"}`))
			typ, d := reviewReply(t, c)
			isWrite := false
			for _, w := range writes {
				isWrite = isWrite || w == op
			}
			if isWrite && !control {
				if typ != op || d["request_id"] != "r1" || d["error"] != "read_only" || len(got) != 0 {
					t.Errorf("control off: %s = %s %v, reached the implementation: %v", op, typ, d, got)
				}
				continue
			}
			if d["error"] != nil || len(got) != 1 || got[0] != op {
				t.Errorf("control %v: %s = %v, implementation saw %v", control, op, d, got)
			}
		}
	}
}
