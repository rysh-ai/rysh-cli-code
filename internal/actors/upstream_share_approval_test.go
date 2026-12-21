// SPDX-License-Identifier: Apache-2.0

package actors

// CHROME b A1 (root out/web-chrome-b-design.md amendment A1): a shared pane's tool approvals reach the share's
// owner on rysh.ai. The share upstream turns a local pane.<id>.approval.request / .response into one payload on
// ws.<ws>.share.<sid>.approval: the request as {kind:"request", pane_id, request_id, approval_type, description}
// (no diff, choices, orchestrator or tool call id; description at most 2000 runes) and an answer or withdrawal
// as {kind:"resolved", pane_id, request_id} (no decision, no reason).

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

func approvalEnvelope(t *testing.T, codecs *msg.CodecRegistry, v any) []byte {
	t.Helper()
	payload, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(msg.NATSEnvelope{TypeTag: codecs.TagOf(v), Payload: payload})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestShareApprovalPayloadRequest(t *testing.T) {
	codecs := msg.DefaultCodecRegistry()
	req := &msg.MsgApprovalRequest{
		RequestID: "req-1", OrchestratorID: "orch-secret", ToolCallID: "call-9", Type: msg.ApprovalType("tool"),
		Description: "Run rm -rf build/", Diff: &msg.DiffPayload{}, Choices: []msg.Choice{{}},
	}
	got, ok := shareApprovalPayload(codecs, "p1", approvalEnvelope(t, codecs, req))
	if !ok {
		t.Fatalf("a request was not turned into a share payload")
	}
	var m map[string]any
	if err := json.Unmarshal(got, &m); err != nil {
		t.Fatalf("payload is not JSON: %v", err)
	}
	want := map[string]any{"kind": "request", "pane_id": "p1", "request_id": "req-1", "approval_type": "tool", "description": "Run rm -rf build/"}
	if len(m) != len(want) {
		t.Fatalf("payload keys = %v, want exactly %v", m, want)
	}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("%s = %v, want %v", k, m[k], v)
		}
	}
	for _, leak := range []string{"orch-secret", "call-9", "diff", "choices"} {
		if strings.Contains(string(got), leak) {
			t.Errorf("payload carries %q: %s", leak, got)
		}
	}
}

func TestShareApprovalPayloadDescriptionCut(t *testing.T) {
	codecs := msg.DefaultCodecRegistry()
	req := &msg.MsgApprovalRequest{RequestID: "req-2", Description: strings.Repeat("é", 2500)}
	got, ok := shareApprovalPayload(codecs, "p1", approvalEnvelope(t, codecs, req))
	if !ok {
		t.Fatalf("not turned into a payload")
	}
	var m struct {
		Description string `json:"description"`
	}
	_ = json.Unmarshal(got, &m)
	if n := utf8.RuneCountInString(m.Description); n != 2000 || !utf8.ValidString(m.Description) {
		t.Fatalf("description %d runes (valid %v), want 2000 valid", n, utf8.ValidString(m.Description))
	}
}

func TestShareApprovalPayloadResolved(t *testing.T) {
	codecs := msg.DefaultCodecRegistry()
	resp := &msg.MsgApprovalResponse{RequestID: "req-1", Decision: msg.DecisionNo, Reason: "private reason"}
	got, ok := shareApprovalPayload(codecs, "p1", approvalEnvelope(t, codecs, resp))
	if !ok {
		t.Fatalf("a response was not turned into a resolved payload")
	}
	var m map[string]any
	_ = json.Unmarshal(got, &m)
	want := map[string]any{"kind": "resolved", "pane_id": "p1", "request_id": "req-1"}
	if len(m) != len(want) || m["kind"] != "resolved" || m["pane_id"] != "p1" || m["request_id"] != "req-1" {
		t.Fatalf("resolved payload = %v, want exactly %v", m, want)
	}
	if strings.Contains(string(got), "private reason") {
		t.Fatalf("resolved payload carries the reason: %s", got)
	}
}

func TestShareApprovalPayloadRefusesOthers(t *testing.T) {
	codecs := msg.DefaultCodecRegistry()
	for name, data := range map[string][]byte{
		"not json":      []byte("x"),
		"other message": approvalEnvelope(t, codecs, &msg.MsgPaneVTReply{Screen: []string{"a"}}),
		"no request id": approvalEnvelope(t, codecs, &msg.MsgApprovalRequest{Description: "d"}),
		"empty answer":  approvalEnvelope(t, codecs, &msg.MsgApprovalResponse{Decision: msg.DecisionYes}),
	} {
		if got, ok := shareApprovalPayload(codecs, "p1", data); ok {
			t.Errorf("%s: turned into %s", name, got)
		}
	}
	if _, ok := shareApprovalPayload(codecs, "", approvalEnvelope(t, codecs, &msg.MsgApprovalRequest{RequestID: "r"})); ok {
		t.Errorf("no pane id: turned into a payload")
	}
}

func TestShareApprovalSubjects(t *testing.T) {
	got := shareApprovalLocalSubjects("p1")
	want := []string{msg.T("pane", "p1", "approval", "request"), msg.T("pane", "p1", "approval", "response")}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("local subjects = %v, want %v", got, want)
	}
	u := &UpstreamShareActor{workspace: "ws1", shareID: "sh1"}
	if s := u.shareApprovalSubject(); s != "ws.ws1.share.sh1.approval" {
		t.Fatalf("remote subject = %q", s)
	}
}
