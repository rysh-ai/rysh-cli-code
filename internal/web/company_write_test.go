// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// CC2-1 (0.2.21): company_write rides the socket like the review writes:
// answered to the asking client with its request_id, refused in read-only
// (control off) before anything reaches the follower, and capped with the
// review requests.
func TestCompanyWriteNeedsControlMode(t *testing.T) {
	s := &Server{hub: newHub(), logger: slog.Default()}
	called := false
	s.companyWrite = func(msg.MsgCompanyWrite) (msg.MsgCompanyWriteResult, error) {
		called = true
		return msg.MsgCompanyWriteResult{}, nil
	}
	c := &wsClient{send: make(chan []byte, 2)}
	s.handleClientCommand(c, "company_write", json.RawMessage(`{"request_id":"r1","kind":"order","id":"x","status":"ready"}`))
	typ, d := reviewReply(t, c)
	if typ != "company_write" || d["request_id"] != "r1" || d["error"] != "read_only" || called {
		t.Fatalf("reply %s %v (follower called: %v)", typ, d, called)
	}
}

func TestCompanyWriteAnswersTheAsker(t *testing.T) {
	s := &Server{hub: newHub(), logger: slog.Default()}
	s.SetControl(true)
	var got msg.MsgCompanyWrite
	s.companyWrite = func(m msg.MsgCompanyWrite) (msg.MsgCompanyWriteResult, error) {
		got = m
		return msg.MsgCompanyWriteResult{Result: json.RawMessage(`{"status":"closed"}`), Permission: "enquiry.update"}, nil
	}
	c := &wsClient{send: make(chan []byte, 4)}
	s.handleClientCommand(c, "company_write", json.RawMessage(`{"request_id":"r1","kind":"enquiry","id":"e1","status":"closed","owner_note":"called"}`))
	typ, d := reviewReply(t, c)
	if typ != "company_write" || d["request_id"] != "r1" || d["ok"] != true || d["error"] != nil {
		t.Fatalf("reply %s %v", typ, d)
	}
	if r, _ := d["result"].(map[string]any); r["status"] != "closed" {
		t.Errorf("result %v", d["result"])
	}
	if got.Kind != "enquiry" || got.ID != "e1" || got.Status != "closed" || got.OwnerNote == nil || *got.OwnerNote != "called" {
		t.Errorf("the follower got %+v", got)
	}
	if len(s.hub.broadcast) != 0 {
		t.Error("a write reply went through the hub; it must reach the asking client only")
	}

	s.companyWrite = func(m msg.MsgCompanyWrite) (msg.MsgCompanyWriteResult, error) {
		if m.OwnerNote != nil {
			t.Errorf("no owner_note sent, got %q", *m.OwnerNote)
		}
		return msg.MsgCompanyWriteResult{Error: "permission_required", Message: "not ticked", Permission: "order.status"}, nil
	}
	s.handleClientCommand(c, "company_write", json.RawMessage(`{"request_id":"r2","kind":"order","id":"o1","status":"ready"}`))
	if _, d = reviewReply(t, c); d["error"] != "permission_required" || d["permission"] != "order.status" || d["ok"] != nil {
		t.Errorf("refusal %v", d)
	}

	s.companyWrite = func(msg.MsgCompanyWrite) (msg.MsgCompanyWriteResult, error) {
		return msg.MsgCompanyWriteResult{}, errors.New("nats: timeout")
	}
	s.handleClientCommand(c, "company_write", json.RawMessage(`{"request_id":"r3","kind":"order","id":"o1","status":"ready"}`))
	if _, d = reviewReply(t, c); d["error"] != "unavailable" {
		t.Errorf("no follower: %v", d)
	}
}

func TestCompanyWriteWithoutRequestIDOrOverTheCap(t *testing.T) {
	s := &Server{hub: newHub(), logger: slog.Default()}
	s.SetControl(true)
	release := make(chan struct{})
	s.companyWrite = func(msg.MsgCompanyWrite) (msg.MsgCompanyWriteResult, error) {
		<-release
		return msg.MsgCompanyWriteResult{}, nil
	}
	c := &wsClient{send: make(chan []byte, 16)}
	s.handleClientCommand(c, "company_write", json.RawMessage(`{"kind":"order"}`))
	select {
	case raw := <-c.send:
		t.Fatalf("answered a request with no request_id: %s", raw)
	case <-time.After(100 * time.Millisecond):
	}
	for i := 0; i < reviewMaxInFlight; i++ {
		s.handleClientCommand(c, "company_write", json.RawMessage(`{"request_id":"h","kind":"order"}`))
	}
	s.handleClientCommand(c, "company_write", json.RawMessage(`{"request_id":"over","kind":"order"}`))
	if _, d := reviewReply(t, c); d["request_id"] != "over" || d["error"] != "busy" {
		t.Errorf("over the cap: %v", d)
	}
	close(release)
}

// CC2-3: the Books kinds through the same command. An entry passes as is, a
// receipt's data_b64 is decoded here (a bad one never reaches the follower),
// the request_id rides along as the idempotency key, and a receipt waits
// longer (A1).
func TestCompanyWriteBooksKinds(t *testing.T) {
	s := &Server{hub: newHub(), logger: slog.Default()}
	s.SetControl(true)
	var got []msg.MsgCompanyWrite
	s.companyWrite = func(m msg.MsgCompanyWrite) (msg.MsgCompanyWriteResult, error) {
		got = append(got, m)
		return msg.MsgCompanyWriteResult{Permission: "ledger.write"}, nil
	}
	c := &wsClient{send: make(chan []byte, 8)}
	s.handleClientCommand(c, "company_write", json.RawMessage(`{"request_id":"req-0001","kind":"ledger_entry","entry":{"entry_date":"2026-11-18","direction":"out","amount_pence":1250,"category":"office","note":"paper"}}`))
	if _, d := reviewReply(t, c); d["ok"] != true {
		t.Fatalf("entry reply %v", d)
	}
	e := got[0].Entry
	if got[0].Kind != "ledger_entry" || got[0].IdempotencyKey != "req-0001" || e == nil || *e.EntryDate != "2026-11-18" || *e.AmountPence != 1250 || *e.Category != "office" || e.VATPence != nil {
		t.Fatalf("entry got %+v %+v", got[0], e)
	}

	s.handleClientCommand(c, "company_write", json.RawMessage(`{"request_id":"req-0002","kind":"receipt","id":"e1","file_name":"paper.pdf","data_b64":"JVBERi0xLjQgeA=="}`))
	reviewReply(t, c)
	if got[1].Kind != "receipt" || got[1].ID != "e1" || got[1].FileName != "paper.pdf" || string(got[1].Data) != "%PDF-1.4 x" || got[1].IdempotencyKey != "req-0002" {
		t.Fatalf("receipt got %+v", got[1])
	}

	s.handleClientCommand(c, "company_write", json.RawMessage(`{"request_id":"req-0003","kind":"receipt","id":"e1","file_name":"a.pdf","data_b64":"%%% not base64"}`))
	if _, d := reviewReply(t, c); d["error"] != "bad_request" || len(got) != 2 {
		t.Fatalf("bad base64: %v (follower calls %d)", d, len(got))
	}

	if companyWriteTimeoutFor("receipt") != 70*time.Second || companyWriteTimeoutFor("ledger_entry") != 20*time.Second || companyWriteTimeoutFor("order") != 20*time.Second {
		t.Fatalf("timeouts %v %v", companyWriteTimeoutFor("receipt"), companyWriteTimeoutFor("ledger_entry"))
	}
}

// security-lead F-1 (CC2-3): VAT in any letter case reaches the follower as
// VATPence (refused there, A9), and a field the entry does not know is never
// passed on to the server.
func TestCompanyWriteEntryVATAnyCaseAndNoExtraFields(t *testing.T) {
	s := &Server{hub: newHub(), logger: slog.Default()}
	s.SetControl(true)
	var got []msg.MsgCompanyWrite
	s.companyWrite = func(m msg.MsgCompanyWrite) (msg.MsgCompanyWriteResult, error) {
		got = append(got, m)
		return msg.MsgCompanyWriteResult{}, nil
	}
	c := &wsClient{send: make(chan []byte, 8)}
	for _, k := range []string{"VAT_PENCE", "Vat_Pence", "vat_pence"} {
		s.handleClientCommand(c, "company_write", json.RawMessage(`{"request_id":"r-vat-case","kind":"ledger_entry","id":"e1","entry":{"`+k+`":5}}`))
		reviewReply(t, c)
		if e := got[len(got)-1].Entry; e == nil || e.VATPence == nil || *e.VATPence != 5 {
			t.Fatalf("%s did not reach VATPence: %+v", k, e)
		}
	}
	s.handleClientCommand(c, "company_write", json.RawMessage(`{"request_id":"r-extra","kind":"ledger_entry","id":"e1","entry":{"note":"x","source":"manual","created_by":"u"}}`))
	reviewReply(t, c)
	b, _ := json.Marshal(got[len(got)-1].Entry)
	if string(b) != `{"note":"x"}` {
		t.Fatalf("passed on %s", b)
	}
}

// security-lead N-b (ledger 420): data_b64 longer than a 5 MiB file can
// encode to is refused before it is decoded or reaches the follower.
func TestCompanyWriteBoundsTheReceiptBeforeDecoding(t *testing.T) {
	s := &Server{hub: newHub(), logger: slog.Default()}
	s.SetControl(true)
	called := false
	s.companyWrite = func(msg.MsgCompanyWrite) (msg.MsgCompanyWriteResult, error) {
		called = true
		return msg.MsgCompanyWriteResult{}, nil
	}
	c := &wsClient{send: make(chan []byte, 2)}
	big := strings.Repeat("AAAA", (5<<20)/3+2)
	s.handleClientCommand(c, "company_write", json.RawMessage(`{"request_id":"r-big","kind":"receipt","id":"e1","file_name":"a.pdf","data_b64":"`+big+`"}`))
	if _, d := reviewReply(t, c); d["error"] != "bad_request" || called {
		t.Fatalf("reply %v (follower called: %v)", d, called)
	}
}
