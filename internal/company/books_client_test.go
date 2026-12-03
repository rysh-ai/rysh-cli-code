// SPDX-License-Identifier: Apache-2.0

package company

import (
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// CC2-3: the Books writes on the wire: JSON for an entry, one multipart file
// (field "file") for a receipt, the Idempotency-Key on the two POSTs, and the
// server's not_manual / vat_not_allowed refusals as their own errors.
func TestClientBooksWrites(t *testing.T) {
	const co, entry = "11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222"
	type seen struct{ method, path, ctype, idem, body, file, name string }
	var reqs []seen
	status, reply := http.StatusCreated, `{"id":"e1"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := seen{method: r.Method, path: r.URL.Path, ctype: r.Header.Get("Content-Type"), idem: r.Header.Get("Idempotency-Key")}
		if mt, params, _ := mime.ParseMediaType(s.ctype); mt == "multipart/form-data" {
			mr := multipart.NewReader(r.Body, params["boundary"])
			for {
				p, err := mr.NextPart()
				if err != nil {
					break
				}
				b, _ := io.ReadAll(p)
				if p.FormName() == "file" {
					s.file, s.name = string(b), p.FileName()
				}
			}
		} else {
			b, _ := io.ReadAll(r.Body)
			s.body = string(b)
		}
		reqs = append(reqs, s)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(reply))
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "rysh_key")
	ctx := context.Background()
	base := "/api/ai-native-companies/" + co + "/accountant/ledger"

	amt := int64(1250)
	if _, err := c.CreateLedgerEntry(ctx, co, msg.CompanyLedgerEntry{EntryDate: strp("2026-11-18"), Direction: strp("out"), AmountPence: &amt, Category: strp("office")}, "req-0001"); err != nil {
		t.Fatal(err)
	}
	if got := reqs[0]; got.method != http.MethodPost || got.path != base || got.ctype != "application/json" || got.idem != "req-0001" ||
		!jsonEq(got.body, `{"entry_date":"2026-11-18","direction":"out","amount_pence":1250,"category":"office"}`) {
		t.Fatalf("create: %+v", got)
	}
	if _, err := c.CreateLedgerEntry(ctx, co, msg.CompanyLedgerEntry{Note: strp("x")}, ""); err != nil {
		t.Fatal(err)
	}
	if reqs[1].idem != "" {
		t.Fatalf("no key, no header: %+v", reqs[1])
	}

	status, reply = http.StatusOK, `{"id":"e1"}`
	if _, err := c.UpdateLedgerEntry(ctx, co, entry, msg.CompanyLedgerEntry{AmountPence: &amt}); err != nil {
		t.Fatal(err)
	}
	if got := reqs[2]; got.method != http.MethodPatch || got.path != base+"/"+entry || got.idem != "" || !jsonEq(got.body, `{"amount_pence":1250}`) {
		t.Fatalf("update: %+v", got)
	}

	status, reply = http.StatusCreated, `{"id":"r1"}`
	if _, err := c.AddReceipt(ctx, co, entry, "paper.pdf", []byte("%PDF-1.4 x"), "req-0002"); err != nil {
		t.Fatal(err)
	}
	if got := reqs[3]; got.method != http.MethodPost || got.path != base+"/"+entry+"/receipts" || got.idem != "req-0002" ||
		got.file != "%PDF-1.4 x" || got.name != "paper.pdf" || !strings.HasPrefix(got.ctype, "multipart/form-data; boundary=") {
		t.Fatalf("receipt: %+v", got)
	}

	status, reply = http.StatusForbidden, `{"error":"only manual entries","code":"not_manual"}`
	if _, err := c.UpdateLedgerEntry(ctx, co, entry, msg.CompanyLedgerEntry{Note: strp("x")}); !errors.Is(err, ErrNotManual) {
		t.Fatalf("not_manual: %v", err)
	}
	status, reply = http.StatusForbidden, `{"error":"vat is set on the web","code":"vat_not_allowed"}`
	if _, err := c.CreateLedgerEntry(ctx, co, msg.CompanyLedgerEntry{Note: strp("x")}, ""); !errors.Is(err, ErrVATNotAllowed) {
		t.Fatalf("vat_not_allowed: %v", err)
	}
	status, reply = http.StatusConflict, `{"error":"the first request is still being stored","code":"idempotency_in_progress"}`
	if _, err := c.AddReceipt(ctx, co, entry, "a.pdf", []byte("%PDF-1"), "req-0003"); !errors.Is(err, ErrIdempotencyInProgress) {
		t.Fatalf("idempotency_in_progress: %v", err)
	}
}
