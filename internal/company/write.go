// SPDX-License-Identifier: Apache-2.0

package company

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/url"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// CD5 (sprint 0.2.16): named write actions a connect key may hold once the
// owner ticks them for the device under "Connected devices". Default none.

// ErrReadOnly is a write the connect key can never make (403 code read_only).
var ErrReadOnly = errors.New("connect keys are read-only for this action")

// CC2-3 refusals: an edit of an imported (csv/xero) entry (403 not_manual),
// and any VAT from a connect key (403 vat_not_allowed; A9).
var (
	ErrNotManual     = errors.New("only a manual entry can be changed here; an imported entry is changed where it came from")
	ErrVATNotAllowed = errors.New("VAT is set on the web, not from a connected device")
	// ErrIdempotencyInProgress is a repeat of an add or receipt whose first
	// try the server is still storing (409 idempotency_in_progress).
	ErrIdempotencyInProgress = errors.New("the first try is still being saved")
)

// PermissionError is a write refused because the owner has not granted (or
// no longer grants) this device the named permission (403 code
// permission_required).
type PermissionError struct{ Permission string }

func (e *PermissionError) Error() string { return "missing permission " + e.Permission }

// Permissions is the connect key's own grant list (GET .../connect/permissions).
type Permissions struct {
	List     []string             `json:"permissions"`
	ExpireAt map[string]time.Time `json:"permissions_expire_at"`
}

// Has reports whether name is granted (expiry is checked by the caller).
func (p Permissions) Has(name string) bool {
	for _, n := range p.List {
		if n == name {
			return true
		}
	}
	return false
}

// ExpiresAt is when the grant name lapses (zero when unknown or never).
func (p Permissions) ExpiresAt(name string) time.Time { return p.ExpireAt[name] }

// Permissions reads the key's own permissions. Read-only.
func (c *Client) Permissions(ctx context.Context, companyID string) (Permissions, error) {
	var p Permissions
	err := c.get(ctx, "/api/ai-native-companies/"+url.PathEscape(companyID)+"/connect/permissions", &p)
	return p, err
}

// UpdateEnquiry sets an enquiry's status and, when ownerNote is non-nil, its
// owner note (permission enquiry.update; nothing leaves rysh).
func (c *Client) UpdateEnquiry(ctx context.Context, companyID, enquiryID, status string, ownerNote *string) (json.RawMessage, error) {
	body := map[string]any{"status": status}
	if ownerNote != nil {
		body["owner_note"] = *ownerNote
	}
	var raw json.RawMessage
	err := c.do(ctx, "PATCH", "/api/ai-native-companies/"+url.PathEscape(companyID)+"/enquiries/"+url.PathEscape(enquiryID), body, &raw)
	return raw, err
}

// SetOrderStatus sets an order's status (permission order.status).
func (c *Client) SetOrderStatus(ctx context.Context, companyID, orderID, status string) (json.RawMessage, error) {
	var raw json.RawMessage
	err := c.do(ctx, "PATCH", "/api/ai-native-companies/"+url.PathEscape(companyID)+"/orders/"+url.PathEscape(orderID), map[string]any{"status": status}, &raw)
	return raw, err
}

// ledgerPath is the company's Books ledger route.
func ledgerPath(companyID string) string {
	return "/api/ai-native-companies/" + url.PathEscape(companyID) + "/accountant/ledger"
}

// CreateLedgerEntry adds a manual Books entry (permission ledger.write; CC2-3).
func (c *Client) CreateLedgerEntry(ctx context.Context, companyID string, e msg.CompanyLedgerEntry, idemKey string) (json.RawMessage, error) {
	var raw json.RawMessage
	p := ledgerPath(companyID)
	err := c.doIdem(ctx, "POST", p, p, e, idemKey, &raw)
	return raw, err
}

// UpdateLedgerEntry changes the set fields of a manual entry (ledger.write).
func (c *Client) UpdateLedgerEntry(ctx context.Context, companyID, entryID string, e msg.CompanyLedgerEntry) (json.RawMessage, error) {
	var raw json.RawMessage
	err := c.do(ctx, "PATCH", ledgerPath(companyID)+"/"+url.PathEscape(entryID), e, &raw)
	return raw, err
}

// AddReceipt attaches one file to an entry as the multipart field "file"
// (receipt.write). The bytes are never logged or put in an error.
func (c *Client) AddReceipt(ctx context.Context, companyID, entryID, fileName string, data []byte, idemKey string) (json.RawMessage, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", fileName)
	if err != nil {
		return nil, err
	}
	if _, err := fw.Write(data); err != nil {
		return nil, err
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	var raw json.RawMessage
	p := ledgerPath(companyID) + "/" + url.PathEscape(entryID) + "/receipts"
	err = c.send(ctx, "POST", p, p, &body, mw.FormDataContentType(), idemKey, &raw)
	return raw, err
}
