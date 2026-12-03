// SPDX-License-Identifier: Apache-2.0

package company

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// CC2-3 (0.2.21; root out/e12-cc2-3-books-writes-contract.md): the desktop
// app's Books writes through the same door. ledger_entry adds a manual entry
// (no id) or edits one (id); receipt attaches one PDF/PNG/JPEG up to 5 MiB.
// Everything is checked before any request; a key never sets VAT (A9).

func (f *fakeWriteClient) CreateLedgerEntry(_ context.Context, companyID string, e msg.CompanyLedgerEntry, idemKey string) (json.RawMessage, error) {
	b, _ := json.Marshal(e)
	f.calls = append(f.calls, "create "+companyID+" "+string(b)+" key="+idemKey)
	return f.reply, f.writeErr
}

func (f *fakeWriteClient) UpdateLedgerEntry(_ context.Context, companyID, entryID string, e msg.CompanyLedgerEntry) (json.RawMessage, error) {
	b, _ := json.Marshal(e)
	f.calls = append(f.calls, "update "+companyID+" "+entryID+" "+string(b))
	return f.reply, f.writeErr
}

func (f *fakeWriteClient) AddReceipt(_ context.Context, companyID, entryID, fileName string, data []byte, idemKey string) (json.RawMessage, error) {
	f.calls = append(f.calls, fmt.Sprintf("receipt %s %s %s %d key=%s", companyID, entryID, fileName, len(data), idemKey))
	return f.reply, f.writeErr
}

func i64p(n int64) *int64 { return &n }

var (
	pdfBytes  = []byte("%PDF-1.4 receipt")
	pngBytes  = []byte("\x89PNG\r\n\x1a\n....")
	jpegBytes = []byte("\xff\xd8\xff\xe0....")
)

func newEntry() *msg.CompanyLedgerEntry {
	return &msg.CompanyLedgerEntry{EntryDate: strp("2026-11-18"), Direction: strp("out"), AmountPence: i64p(1250), Category: strp("office"), Note: strp("printer paper")}
}

func booksGrants() *fakeWriteClient {
	return &fakeWriteClient{perms: Permissions{List: []string{"read", "ledger.write", "receipt.write"}}, reply: json.RawMessage(`{"id":"e"}`)}
}

func TestBooksWriteRefusesBadRequestsBeforeAnyCall(t *testing.T) {
	edit := func(mod func(*msg.CompanyLedgerEntry)) *msg.CompanyLedgerEntry {
		e := &msg.CompanyLedgerEntry{}
		mod(e)
		return e
	}
	add := func(mod func(*msg.CompanyLedgerEntry)) *msg.CompanyLedgerEntry {
		e := newEntry()
		mod(e)
		return e
	}
	for name, req := range map[string]msg.MsgCompanyWrite{
		"no entry":       {Kind: "ledger_entry"},
		"bad id":         {Kind: "ledger_entry", ID: "../x", Entry: edit(func(e *msg.CompanyLedgerEntry) { e.Note = strp("x") })},
		"empty edit":     {Kind: "ledger_entry", ID: appWriteID, Entry: &msg.CompanyLedgerEntry{}},
		"add no date":    {Kind: "ledger_entry", Entry: add(func(e *msg.CompanyLedgerEntry) { e.EntryDate = nil })},
		"add no amount":  {Kind: "ledger_entry", Entry: add(func(e *msg.CompanyLedgerEntry) { e.AmountPence = nil })},
		"add no dir":     {Kind: "ledger_entry", Entry: add(func(e *msg.CompanyLedgerEntry) { e.Direction = nil })},
		"add no cat":     {Kind: "ledger_entry", Entry: add(func(e *msg.CompanyLedgerEntry) { e.Category = nil })},
		"date":           {Kind: "ledger_entry", Entry: add(func(e *msg.CompanyLedgerEntry) { e.EntryDate = strp("18/11/2026") })},
		"direction":      {Kind: "ledger_entry", Entry: add(func(e *msg.CompanyLedgerEntry) { e.Direction = strp("sideways") })},
		"amount 0":       {Kind: "ledger_entry", Entry: add(func(e *msg.CompanyLedgerEntry) { e.AmountPence = i64p(0) })},
		"amount huge":    {Kind: "ledger_entry", Entry: add(func(e *msg.CompanyLedgerEntry) { e.AmountPence = i64p(LedgerMaxAmountPence + 1) })},
		"category shape": {Kind: "ledger_entry", Entry: add(func(e *msg.CompanyLedgerEntry) { e.Category = strp("Office Supplies") })},
		"note long":      {Kind: "ledger_entry", Entry: add(func(e *msg.CompanyLedgerEntry) { e.Note = strp(strings.Repeat("é", LedgerNoteMax+1)) })},
		"edit amount":    {Kind: "ledger_entry", ID: appWriteID, Entry: edit(func(e *msg.CompanyLedgerEntry) { e.AmountPence = i64p(-5) })},
		"receipt id":     {Kind: "receipt", ID: "nope", FileName: "a.pdf", Data: pdfBytes},
		"receipt name":   {Kind: "receipt", ID: appWriteID, FileName: "", Data: pdfBytes},
		"receipt slash":  {Kind: "receipt", ID: appWriteID, FileName: "a/b.pdf", Data: pdfBytes},
		"receipt bslash": {Kind: "receipt", ID: appWriteID, FileName: `a\b.pdf`, Data: pdfBytes},
		"receipt long":   {Kind: "receipt", ID: appWriteID, FileName: strings.Repeat("a", 201), Data: pdfBytes},
		"receipt empty":  {Kind: "receipt", ID: appWriteID, FileName: "a.pdf"},
		"receipt big":    {Kind: "receipt", ID: appWriteID, FileName: "a.pdf", Data: append(append([]byte{}, pdfBytes...), bytes.Repeat([]byte("x"), ReceiptMaxBytes)...)},
		"receipt type":   {Kind: "receipt", ID: appWriteID, FileName: "a.gif", Data: []byte("GIF89a....")},
		"receipt entry":  {Kind: "receipt", ID: appWriteID, FileName: "a.pdf", Data: pdfBytes, Entry: newEntry()},
	} {
		f := booksGrants()
		got := Write(context.Background(), f, appWriteCompany, req, appWriteNow)
		if got.Error != "bad_request" || got.Message == "" || len(f.calls) != 0 {
			t.Errorf("%s: %+v calls %v", name, got, f.calls)
		}
	}
}

// A9 (security-lead U-27 Q6 R1): a connect key may never set VAT; refused
// here, with the server's own code, before any request.
func TestBooksWriteRefusesVAT(t *testing.T) {
	for _, req := range []msg.MsgCompanyWrite{
		{Kind: "ledger_entry", Entry: func() *msg.CompanyLedgerEntry { e := newEntry(); e.VATPence = i64p(0); return e }()},
		{Kind: "ledger_entry", ID: appWriteID, Entry: &msg.CompanyLedgerEntry{VATPence: i64p(208)}},
	} {
		f := booksGrants()
		got := Write(context.Background(), f, appWriteCompany, req, appWriteNow)
		if got.Error != "vat_not_allowed" || !strings.Contains(got.Message, "web") || len(f.calls) != 0 {
			t.Errorf("%+v calls %v", got, f.calls)
		}
	}
}

func TestBooksWriteSendsOneWriteOnItsOwnGrant(t *testing.T) {
	f := booksGrants()
	got := Write(context.Background(), f, appWriteCompany, msg.MsgCompanyWrite{Kind: "ledger_entry", Entry: newEntry(), IdempotencyKey: "req-0001"}, appWriteNow)
	if got.Error != "" || got.Permission != "ledger.write" || len(f.calls) != 2 ||
		f.calls[1] != `create `+appWriteCompany+` {"entry_date":"2026-11-18","direction":"out","amount_pence":1250,"category":"office","note":"printer paper"} key=req-0001` {
		t.Fatalf("add: %+v calls %v", got, f.calls)
	}

	f = booksGrants()
	got = Write(context.Background(), f, appWriteCompany, msg.MsgCompanyWrite{Kind: "ledger_entry", ID: appWriteID, Entry: &msg.CompanyLedgerEntry{AmountPence: i64p(1300)}}, appWriteNow)
	if got.Error != "" || got.Permission != "ledger.write" || f.calls[1] != "update "+appWriteCompany+" "+appWriteID+` {"amount_pence":1300}` {
		t.Fatalf("edit: %+v calls %v", got, f.calls)
	}

	for _, data := range [][]byte{pdfBytes, pngBytes, jpegBytes} {
		f = booksGrants()
		got = Write(context.Background(), f, appWriteCompany, msg.MsgCompanyWrite{Kind: "receipt", ID: appWriteID, FileName: "paper.pdf", Data: data, IdempotencyKey: "req-0002"}, appWriteNow)
		if got.Error != "" || got.Permission != "receipt.write" || f.calls[1] != fmt.Sprintf("receipt %s %s paper.pdf %d key=req-0002", appWriteCompany, appWriteID, len(data)) {
			t.Fatalf("receipt: %+v calls %v", got, f.calls)
		}
	}

	// Each kind needs its own grant: ledger.write never covers a receipt.
	f = &fakeWriteClient{perms: Permissions{List: []string{"ledger.write"}}}
	got = Write(context.Background(), f, appWriteCompany, msg.MsgCompanyWrite{Kind: "receipt", ID: appWriteID, FileName: "a.pdf", Data: pdfBytes}, appWriteNow)
	if got.Error != "permission_required" || got.Permission != "receipt.write" || len(f.calls) != 1 {
		t.Fatalf("receipt on ledger.write: %+v calls %v", got, f.calls)
	}
	f = &fakeWriteClient{perms: Permissions{List: []string{"receipt.write"}}}
	got = Write(context.Background(), f, appWriteCompany, msg.MsgCompanyWrite{Kind: "ledger_entry", Entry: newEntry()}, appWriteNow)
	if got.Error != "permission_required" || got.Permission != "ledger.write" || len(f.calls) != 1 {
		t.Fatalf("entry on receipt.write: %+v calls %v", got, f.calls)
	}
}

// The app's request_id is the server's Idempotency-Key (A5/A8) only when it
// is a plain token; anything else goes without one.
func TestBooksWriteIdempotencyKeyShape(t *testing.T) {
	for key, want := range map[string]string{
		"0b6f2a1e-3c4d-4e5f-8a9b-0c1d2e3f4a5b": "0b6f2a1e-3c4d-4e5f-8a9b-0c1d2e3f4a5b",
		"short":                                "",
		"has space in it":                      "",
		strings.Repeat("k", 129):               "",
	} {
		f := booksGrants()
		Write(context.Background(), f, appWriteCompany, msg.MsgCompanyWrite{Kind: "ledger_entry", Entry: newEntry(), IdempotencyKey: key}, appWriteNow)
		if !strings.HasSuffix(f.calls[1], " key="+want) {
			t.Errorf("%q: %s", key, f.calls[1])
		}
	}
}

func TestBooksWriteNamesTheServersRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		code string
		says string
	}{
		"imported entry": {ErrNotManual, "not_manual", "web"},
		"vat":            {ErrVATNotAllowed, "vat_not_allowed", "web"},
		"timeout":        {fmt.Errorf("could not reach x: %w", context.DeadlineExceeded), "unavailable", "check the list"},
		"untick":         {&PermissionError{Permission: "ledger.write"}, "permission_required", ""},
		"still saving":   {ErrIdempotencyInProgress, "unavailable", "still being saved"},
	} {
		f := booksGrants()
		f.writeErr = tc.err
		got := Write(context.Background(), f, appWriteCompany, msg.MsgCompanyWrite{Kind: "ledger_entry", ID: appWriteID, Entry: &msg.CompanyLedgerEntry{Note: strp("x")}}, appWriteNow)
		if got.Error != tc.code || !strings.Contains(got.Message, tc.says) || got.Result != nil {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// A1: a receipt gets a longer budget than the other writes.
func TestWriteBudgetPerKind(t *testing.T) {
	if WriteBudget("receipt") != 65*time.Second || WriteBudget("ledger_entry") != 15*time.Second || WriteBudget("order") != 15*time.Second {
		t.Fatalf("budgets %v %v %v", WriteBudget("receipt"), WriteBudget("ledger_entry"), WriteBudget("order"))
	}
}
