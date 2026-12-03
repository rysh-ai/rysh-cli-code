// SPDX-License-Identifier: Apache-2.0

package company

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// CC2-1 (sprint 0.2.21): the rules both write doors share — the company-write
// MCP tools (an agent, every call approved by a human) and the desktop app's
// Enquiries and Orders controls (a person's click, through the daemon's
// company.write). No new grant: only enquiry.update and order.status.

// OwnerNoteMax is the longest owner note a write may carry.
const OwnerNoteMax = 2000

var (
	idRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

	// EnquiryStatuses and OrderStatuses are the states the server accepts.
	EnquiryStatuses = map[string]bool{"new": true, "contacted": true, "confirmed": true, "closed": true, "declined": true}
	OrderStatuses   = map[string]bool{"received": true, "accepted": true, "ready": true, "completed": true, "cancelled": true}
)

// CC2-3 (0.2.21; root out/e12-cc2-3-books-writes-contract.md): the Books
// writes, checked here as the server checks them so a refusal costs no
// request. The server's category chart is not copied (A2): only its shape.
const (
	LedgerMaxAmountPence = 100_000_000_000 // £1bn, the server's cap
	LedgerNoteMax        = 500             // runes
	ReceiptMaxBytes      = 5 << 20
	receiptNameMax       = 200
)

var (
	categoryRe = regexp.MustCompile(`^[a-z_]{1,40}$`)
	idemKeyRe  = regexp.MustCompile(`^[A-Za-z0-9._:-]{8,128}$`)
)

// WriteBudget bounds one app write of kind, the permissions read and the
// write together (A1): a receipt upload gets longer than the rest.
func WriteBudget(kind string) time.Duration {
	if kind == "receipt" {
		return 65 * time.Second
	}
	return 15 * time.Second
}

// ValidID reports whether s is a record id (a UUID), so it is safe in a path.
func ValidID(s string) bool { return idRe.MatchString(s) }

// Active reports whether name is granted and not lapsed at now.
func (p Permissions) Active(name string, now time.Time) bool {
	exp := p.ExpiresAt(name)
	return p.Has(name) && (exp.IsZero() || now.Before(exp))
}

// WriteClient is the part of Client a write needs.
type WriteClient interface {
	Permissions(ctx context.Context, companyID string) (Permissions, error)
	UpdateEnquiry(ctx context.Context, companyID, enquiryID, status string, ownerNote *string) (json.RawMessage, error)
	SetOrderStatus(ctx context.Context, companyID, orderID, status string) (json.RawMessage, error)
	CreateLedgerEntry(ctx context.Context, companyID string, e msg.CompanyLedgerEntry, idemKey string) (json.RawMessage, error)
	UpdateLedgerEntry(ctx context.Context, companyID, entryID string, e msg.CompanyLedgerEntry) (json.RawMessage, error)
	AddReceipt(ctx context.Context, companyID, entryID, fileName string, data []byte, idemKey string) (json.RawMessage, error)
}

// Write makes one app write: it checks the request, reads the key's own
// permissions, and sends the write only when the grant is active. A refusal
// sends nothing and says why.
func Write(ctx context.Context, c WriteClient, companyID string, req msg.MsgCompanyWrite, now time.Time) msg.MsgCompanyWriteResult {
	bad := func(m string) msg.MsgCompanyWriteResult {
		return msg.MsgCompanyWriteResult{Error: "bad_request", Message: m}
	}
	var permission string
	var write func() (json.RawMessage, error)
	switch req.Kind {
	case "enquiry":
		switch {
		case !ValidID(req.ID):
			return bad("id must be the enquiry's id (a UUID)")
		case !EnquiryStatuses[req.Status]:
			return bad("status must be one of new, contacted, confirmed, closed, declined")
		case req.OwnerNote != nil && len(*req.OwnerNote) > OwnerNoteMax:
			return bad(fmt.Sprintf("owner_note is longer than %d characters", OwnerNoteMax))
		}
		permission = "enquiry.update"
		write = func() (json.RawMessage, error) {
			return c.UpdateEnquiry(ctx, companyID, req.ID, req.Status, req.OwnerNote)
		}
	case "order":
		switch {
		case !ValidID(req.ID):
			return bad("id must be the order's id (a UUID)")
		case !OrderStatuses[req.Status]:
			return bad("status must be one of received, accepted, ready, completed, cancelled")
		case req.OwnerNote != nil:
			return bad("an order has no owner note")
		}
		permission = "order.status"
		write = func() (json.RawMessage, error) { return c.SetOrderStatus(ctx, companyID, req.ID, req.Status) }
	case "ledger_entry":
		e := req.Entry
		switch {
		case e == nil:
			return bad("entry is missing")
		case e.VATPence != nil:
			return msg.MsgCompanyWriteResult{Error: "vat_not_allowed", Message: ErrVATNotAllowed.Error()}
		case req.ID != "" && !ValidID(req.ID):
			return bad("id must be the entry's id (a UUID)")
		}
		if m := checkLedgerEntry(*e, req.ID == ""); m != "" {
			return bad(m)
		}
		permission = "ledger.write"
		key := idemKey(req.IdempotencyKey)
		if req.ID == "" {
			write = func() (json.RawMessage, error) { return c.CreateLedgerEntry(ctx, companyID, *e, key) }
		} else {
			write = func() (json.RawMessage, error) { return c.UpdateLedgerEntry(ctx, companyID, req.ID, *e) }
		}
	case "receipt":
		if m := checkReceipt(req); m != "" {
			return bad(m)
		}
		permission = "receipt.write"
		key := idemKey(req.IdempotencyKey)
		write = func() (json.RawMessage, error) {
			return c.AddReceipt(ctx, companyID, req.ID, req.FileName, req.Data, key)
		}
	default:
		return bad("kind must be enquiry, order, ledger_entry or receipt")
	}

	perms, err := c.Permissions(ctx, companyID)
	if err != nil {
		return msg.MsgCompanyWriteResult{Error: "write_failed", Message: "could not read this device's permissions: " + err.Error()}
	}
	missing := msg.MsgCompanyWriteResult{Error: "permission_required", Permission: permission,
		Message: "the owner has not allowed " + permission + " for this device (Connected devices, on the company's Overview on the web)"}
	if !perms.Active(permission, now) {
		return missing
	}

	raw, err := write()
	var pe *PermissionError
	switch {
	case errors.As(err, &pe):
		return missing
	case errors.Is(err, ErrReadOnly):
		return msg.MsgCompanyWriteResult{Error: "not_allowed", Message: "the server does not allow this write for connect keys"}
	case errors.Is(err, ErrNotManual):
		return msg.MsgCompanyWriteResult{Error: "not_manual", Message: ErrNotManual.Error() + " (on the web)"}
	case errors.Is(err, ErrVATNotAllowed):
		return msg.MsgCompanyWriteResult{Error: "vat_not_allowed", Message: ErrVATNotAllowed.Error()}
	case errors.Is(err, ErrIdempotencyInProgress):
		return msg.MsgCompanyWriteResult{Error: "unavailable", Message: "the first try is still being saved; check the list in a moment"}
	case errors.Is(err, context.DeadlineExceeded):
		// One try, never retried here: the server may have saved it.
		return msg.MsgCompanyWriteResult{Error: "unavailable", Message: "the server did not answer in time; it may have been saved, so check the list before trying again"}
	case err != nil:
		return msg.MsgCompanyWriteResult{Error: "write_failed", Message: "the write failed: " + err.Error()}
	}
	return msg.MsgCompanyWriteResult{Result: raw, Permission: permission, ExpiresAt: perms.ExpiresAt(permission)}
}

// checkLedgerEntry is the server's entry rule for each field present; an add
// needs date, direction, amount and category. "" when it passes.
func checkLedgerEntry(e msg.CompanyLedgerEntry, add bool) string {
	if add && (e.EntryDate == nil || e.Direction == nil || e.AmountPence == nil || e.Category == nil) {
		return "a new entry needs entry_date, direction, amount_pence and category"
	}
	if !add && e.EntryDate == nil && e.Direction == nil && e.AmountPence == nil && e.Category == nil && e.Note == nil {
		return "an edit needs at least one field"
	}
	if e.EntryDate != nil {
		if _, err := time.Parse("2006-01-02", *e.EntryDate); err != nil {
			return "entry_date must be YYYY-MM-DD"
		}
	}
	if e.Direction != nil && *e.Direction != "in" && *e.Direction != "out" {
		return "direction must be in or out"
	}
	if e.AmountPence != nil && (*e.AmountPence <= 0 || *e.AmountPence > LedgerMaxAmountPence) {
		return "amount_pence must be 1 to 100000000000"
	}
	if e.Category != nil && !categoryRe.MatchString(*e.Category) {
		return "category must be one of the chart's names (lower case, as on the web)"
	}
	if e.Note != nil && utf8.RuneCountInString(*e.Note) > LedgerNoteMax {
		return fmt.Sprintf("note is longer than %d characters", LedgerNoteMax)
	}
	return ""
}

// checkReceipt is the receipt rule: an entry id, a plain file name, 1 byte to
// 5 MiB of PDF, PNG or JPEG (by its first bytes; the server sniffs again).
func checkReceipt(req msg.MsgCompanyWrite) string {
	switch {
	case !ValidID(req.ID):
		return "id must be the entry's id (a UUID)"
	case req.Entry != nil:
		return "a receipt carries no entry"
	case req.FileName == "" || len(req.FileName) > receiptNameMax || strings.ContainsAny(req.FileName, `/\`):
		return "file_name must be 1 to 200 bytes with no / or \\"
	case len(req.Data) == 0 || len(req.Data) > ReceiptMaxBytes:
		return "the file must be 1 byte to 5 MB"
	case !bytes.HasPrefix(req.Data, []byte("%PDF-")) && !bytes.HasPrefix(req.Data, []byte("\x89PNG\r\n\x1a\n")) && !bytes.HasPrefix(req.Data, []byte{0xff, 0xd8, 0xff}):
		return "the file must be a PDF, PNG or JPEG"
	}
	return ""
}

// idemKey is the app's request_id as the server's Idempotency-Key, or ""
// when it is not a plain token.
func idemKey(s string) string {
	if idemKeyRe.MatchString(s) {
		return s
	}
	return ""
}
