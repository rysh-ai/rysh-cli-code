// SPDX-License-Identifier: Apache-2.0

package web

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// WEB-FULL a: the host side of the web app's calls framed over a session
// share. These pin the trust boundary: who may call (only the registrant),
// what may run (the allow-list; everything else "not over relay yet") and
// that every call is audited without its payload.

// relayMarker sits in every payload; the audit file must never carry it.
const relayMarker = "RELAY-PAYLOAD-MARKER-7f3a"

type relayHarness struct {
	s   *Server
	nc  *nats.Conn
	dir string

	mu  sync.Mutex
	ops []string
}

func newRelayHarness(t *testing.T) *relayHarness {
	t.Helper()
	nc := startInProcessNATS(t)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	h := &relayHarness{nc: nc, dir: t.TempDir()}
	h.s = NewServer(0, "relay-session", pub, nc, pub.Codecs())
	h.s.SetControl(true)
	h.s.SetReview(func(op string, data json.RawMessage) (any, string, string) {
		h.mu.Lock()
		h.ops = append(h.ops, op)
		h.mu.Unlock()
		return map[string]any{"repo": "rysh-cli", "files": []any{}}, "", ""
	})
	return h
}

func (h *relayHarness) reviewOps() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.ops...)
}

func (h *relayHarness) serve(t *testing.T, who RelayCaller, req RelayRequest) RelayResponse {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	who.RyshDir = h.dir
	return h.s.ServeRelay(ctx, who, req)
}

func (h *relayHarness) audit(t *testing.T) []AuditEntry {
	t.Helper()
	f, err := os.Open(filepath.Join(h.dir, "audit", "remote.jsonl"))
	if err != nil {
		t.Fatalf("no relay audit file: %v", err)
	}
	defer f.Close()
	var out []AuditEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		if strings.Contains(sc.Text(), relayMarker) {
			t.Errorf("an audit line carries the payload: %s", sc.Text())
		}
		var e AuditEntry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatalf("audit line: %v", err)
		}
		out = append(out, e)
	}
	return out
}

func markedData(fields map[string]any) json.RawMessage {
	fields["note"] = relayMarker
	b, _ := json.Marshal(fields)
	return b
}

func relayName(req RelayRequest) string {
	return strings.TrimSpace(req.Kind + " " + req.Method + " " + req.Path + req.Action)
}

func TestRelayAPIAllowListRefusesWrites(t *testing.T) {
	h := newRelayHarness(t)
	owner := RelayCaller{Sender: "user-1", Registrant: "user-1", ShareID: "share-1"}

	inbox, err := h.nc.SubscribeSync(msg.T("ws", "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	paneInbox, err := h.nc.SubscribeSync(msg.T("pane", "p1", "inbox"))
	if err != nil {
		t.Fatal(err)
	}

	refused := []RelayRequest{
		// review writes beyond a comment: a turn to the agent, a merge
		{Kind: "ws", Action: "review_send"},
		{Kind: "ws", Action: "review_approve"},
		{Kind: "ws", Action: "merge_approve"},
		{Kind: "ws", Action: "conflict_send"},
		{Kind: "ws", Action: "comment_delete"},
		{Kind: "ws", Action: "comment_state"},
		// pane, layout, agent and admin commands the socket otherwise takes
		{Kind: "ws", Action: "raw_key_input"},
		{Kind: "ws", Action: "create_pane"},
		{Kind: "ws", Action: "close_pane"},
		{Kind: "ws", Action: "task_command"},
		{Kind: "ws", Action: "share_entity"},
		{Kind: "ws", Action: "share_control"},
		{Kind: "ws", Action: "webpane_open"},
		{Kind: "ws", Action: "company_write"},
		{Kind: "ws", Action: "agent_prompt"},
		{Kind: "ws", Action: "humanoid_channel_start"},
		{Kind: "ws", Action: "remote_forward_command"},
		{Kind: "ws", Action: "artifact_publish"},
		{Kind: "ws", Action: ""},
		// http writes, admin, files, ports, voice
		{Kind: "http", Method: "POST", Path: "/api/control/pairings/approve"},
		{Kind: "http", Method: "POST", Path: "/api/control/panes/p1/checkpoints/1/restore"},
		{Kind: "http", Method: "POST", Path: "/api/devices/approve"},
		{Kind: "http", Method: "GET", Path: "/api/devices"},
		{Kind: "http", Method: "POST", Path: "/api/ports/forward"},
		{Kind: "http", Method: "POST", Path: "/api/voice/transcribe"},
		{Kind: "http", Method: "POST", Path: "/api/packages/control/install"},
		{Kind: "http", Method: "POST", Path: "/api/auth/login"},
		{Kind: "http", Method: "GET", Path: "/fs/read"},
		{Kind: "http", Method: "GET", Path: "/fs/list"},
		{Kind: "http", Method: "GET", Path: "/ws"},
		// an allowed path with the wrong method, or not written exactly
		{Kind: "http", Method: "POST", Path: "/api/workspaces"},
		{Kind: "http", Method: "DELETE", Path: "/api/env"},
		{Kind: "http", Method: "GET", Path: "/api/env/../devices"},
		{Kind: "http", Method: "GET", Path: "/api//env"},
		{Kind: "http", Method: "GET", Path: "/api/env?x=1"},
		{Kind: "http", Method: "get", Path: "/api/env"},
		{Kind: "nats", Action: "diff_files"},
		{Kind: "", Path: "/api/env"},
	}
	for i, req := range refused {
		req.ID = fmt.Sprintf("r%d", i)
		req.Data = markedData(map[string]any{"request_id": req.ID, "pane_id": "p1"})
		got := h.serve(t, owner, req)
		if got.ID != req.ID {
			t.Errorf("%s: answer id %q, want %q", relayName(req), got.ID, req.ID)
		}
		if got.Status != http.StatusNotImplemented || !strings.Contains(got.Error, "not over relay yet") {
			t.Errorf("%s: status %d error %q, want 501 \"not over relay yet\"", relayName(req), got.Status, got.Error)
		}
	}
	if ops := h.reviewOps(); len(ops) != 0 {
		t.Errorf("refused calls reached the review implementation: %v", ops)
	}
	if m, err := inbox.NextMsg(300 * time.Millisecond); err == nil {
		t.Errorf("a refused call published to ws.inbox: %s", m.Data)
	}
	if m, err := paneInbox.NextMsg(10 * time.Millisecond); err == nil {
		t.Errorf("a refused call published to the pane inbox: %s", m.Data)
	}

	// The allow-list: reads, the approval response, a review comment.
	approvals, err := h.nc.SubscribeSync(msg.T("pane", "p1", "approval", "response"))
	if err != nil {
		t.Fatal(err)
	}
	// An answer needs a request open on its pane (CHROME b A2-cli).
	h.listenApprovals(t)
	h.askApproval(t, "p1", "req-9")
	allowed := []RelayRequest{
		{ID: "ok1", Kind: "ws", Action: "diff_files", Data: markedData(map[string]any{"request_id": "q1", "pane_id": "p1"})},
		{ID: "ok2", Kind: "ws", Action: "diff_file", Data: markedData(map[string]any{"request_id": "q2", "pane_id": "p1", "path": "a.go"})},
		{ID: "ok3", Kind: "ws", Action: "comment_list", Data: markedData(map[string]any{"request_id": "q3", "pane_id": "p1"})},
		{ID: "ok4", Kind: "ws", Action: "comment_add", Data: markedData(map[string]any{"request_id": "q4", "pane_id": "p1", "body": "why?"})},
		{ID: "ok5", Kind: "ws", Action: "approval_response", Data: markedData(map[string]any{"pane_id": "p1", "request_id": "req-9", "decision": "yes"})},
		{ID: "ok6", Kind: "http", Method: "GET", Path: "/api/workspaces"},
	}
	for _, req := range allowed {
		got := h.serve(t, owner, req)
		if got.ID != req.ID || got.Status != http.StatusOK || got.Error != "" {
			t.Errorf("allowed %s: id %q status %d error %q, want 200", relayName(req), got.ID, got.Status, got.Error)
		}
	}
	if ops := h.reviewOps(); strings.Join(ops, ",") != "diff_files,diff_file,comment_list,comment_add" {
		t.Errorf("review ops = %v, want diff_files,diff_file,comment_list,comment_add", ops)
	}
	if m, err := approvals.NextMsg(2 * time.Second); err != nil {
		t.Errorf("the relayed approval did not reach pane.p1.approval.response: %v", err)
	} else if !strings.Contains(string(m.Data), "req-9") {
		t.Errorf("approval message = %s", m.Data)
	}

	// A body over the cap is refused before it is parsed.
	big := RelayRequest{ID: "big", Kind: "ws", Action: "comment_add",
		Data: markedData(map[string]any{"request_id": "q5", "pane_id": "p1", "body": strings.Repeat("x", 2<<20)})}
	if got := h.serve(t, owner, big); got.Status != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized call: status %d, want 413", got.Status)
	}

	entries := h.audit(t)
	if want := len(refused) + len(allowed) + 1; len(entries) != want {
		t.Fatalf("audit lines = %d, want one per call (%d)", len(entries), want)
	}
	for i, e := range entries {
		wantResult := "refused"
		if i >= len(refused) && i < len(refused)+len(allowed) {
			wantResult = "ok"
		}
		if e.Route != "relay" || e.Action != "api" || e.Source != "user-1" || e.Result != wantResult {
			t.Errorf("audit line %d = %+v, want route relay, action api, source user-1, result %s", i, e, wantResult)
		}
		if !strings.Contains(e.Detail, "share=share-1") {
			t.Errorf("audit line %d detail %q names no share", i, e.Detail)
		}
	}
}

func TestRelayAPIOnlyRegistrant(t *testing.T) {
	h := newRelayHarness(t)
	read := func(id string) RelayRequest {
		return RelayRequest{ID: id, Kind: "ws", Action: "diff_files",
			Data: markedData(map[string]any{"request_id": id, "pane_id": "p1"})}
	}
	approve := RelayRequest{ID: "ap", Kind: "ws", Action: "approval_response",
		Data: markedData(map[string]any{"pane_id": "p1", "request_id": "req-1", "decision": "yes"})}
	approvals, err := h.nc.SubscribeSync(msg.T("pane", "p1", "approval", "response"))
	if err != nil {
		t.Fatal(err)
	}

	strangers := []RelayCaller{
		{Sender: "user-2", Registrant: "user-1", ShareID: "share-1"}, // another signed-in user
		{Sender: "", Registrant: "user-1", ShareID: "share-1"},       // no server stamp
		{Sender: "", Registrant: "", ShareID: "share-1"},             // own id not known yet
		{Sender: "user-1", Registrant: "", ShareID: "share-1"},       // own id not known yet
		{Sender: "USER-1", Registrant: "user-1", ShareID: "share-1"}, // not the same id
		{Sender: "user-1 ", Registrant: "user-1", ShareID: "share-1"},
	}
	for i, who := range strangers {
		for _, req := range []RelayRequest{read(fmt.Sprintf("s%d", i)), approve} {
			got := h.serve(t, who, req)
			if got.Status != http.StatusForbidden || !strings.Contains(got.Error, "only the sharer") {
				t.Errorf("sender %q registrant %q %s: status %d error %q, want 403 \"only the sharer\"",
					who.Sender, who.Registrant, req.Action, got.Status, got.Error)
			}
			if got.ID != req.ID {
				t.Errorf("refusal id %q, want %q", got.ID, req.ID)
			}
		}
	}
	if ops := h.reviewOps(); len(ops) != 0 {
		t.Errorf("a stranger's call reached the review implementation: %v", ops)
	}
	if m, err := approvals.NextMsg(300 * time.Millisecond); err == nil {
		t.Errorf("a stranger's approval was published: %s", m.Data)
	}

	entries := h.audit(t)
	if len(entries) != 2*len(strangers) {
		t.Fatalf("audit lines = %d, want %d", len(entries), 2*len(strangers))
	}
	for i, e := range entries {
		if e.Route != "relay" || e.Action != "api" || e.Result != "refused" || !strings.Contains(e.Detail, "scope=sender") {
			t.Errorf("audit line %d = %+v, want relay api refused scope=sender", i, e)
		}
	}

	// The registrant's own call goes through.
	if got := h.serve(t, RelayCaller{Sender: "user-1", Registrant: "user-1", ShareID: "share-1"}, read("own")); got.Status != http.StatusOK {
		t.Errorf("registrant's read: status %d error %q, want 200", got.Status, got.Error)
	}
}
