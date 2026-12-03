// SPDX-License-Identifier: Apache-2.0

// Package company follows one AI-native company on the upstream rysh-server
// for a session bound to it (design 037, "Company Connect"): a REST client
// that reads the company's state with the read-only workspace key, and a
// follower that keeps a snapshot fresh from live NATS hints and a poll.
package company

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/limits"
	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

var (
	// ErrUnauthorized is the server refusing the key. It is the one error the
	// follower treats specially: the key was revoked from the dashboard (or the
	// company was deleted), and polling harder will not help.
	ErrUnauthorized = errors.New("the server rejected this company's key — reconnect from the dashboard")
	// ErrBooksNotEnabled is the accountant routes' 404 {code:"not_enabled"}:
	// the server flag is off, or (ledger, connect key) the company's
	// bookkeeping assistant service is not on.
	ErrBooksNotEnabled = errors.New("the bookkeeping assistant is not enabled for this company")
	errNotFound        = errors.New("not found")
)

// The not_enabled answers that are not Books itself (CC2-3). Each keeps the
// server's own words, written here, so no server free text reaches an error.
var (
	// ErrReceiptsNotEnabled: the server keeps no receipts (no receipt store),
	// whether or not Books is on.
	ErrReceiptsNotEnabled = errors.New("receipts are not available on this server")
	// ErrNotEnabled matches every not_enabled answer, ErrBooksNotEnabled too.
	ErrNotEnabled = errors.New("not enabled on this server")
)

// featuresOff maps the server's not_enabled words (rysh-server
// accountant_*.go) to the error that says them. Any other words are Books off.
var featuresOff = map[string]error{
	"receipts are not available on this server":  ErrReceiptsNotEnabled,
	"year totals are not available":              errors.New("year totals are not available"),
	"the VAT return draft is not available":      errors.New("the VAT return draft is not available"),
	"the annual accounts draft is not available": errors.New("the annual accounts draft is not available"),
	"the company registers are not enabled":      errors.New("the company registers are not enabled"),
}

// notEnabled is one not_enabled answer: it says what is off and matches
// ErrNotEnabled as well as its own error.
type notEnabled struct{ err error }

func (e notEnabled) Error() string        { return e.err.Error() }
func (e notEnabled) Unwrap() error        { return e.err }
func (e notEnabled) Is(target error) bool { return target == ErrNotEnabled }

func notEnabledError(serverText string) error {
	if err, ok := featuresOff[serverText]; ok {
		return notEnabled{err}
	}
	return notEnabled{ErrBooksNotEnabled}
}

// Client reads a company over the owner routes with a connect key.
type Client struct {
	BaseURL string
	APIKey  string
	HTTP    *http.Client
}

func NewClient(baseURL, apiKey string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		APIKey:  strings.TrimSpace(apiKey),
		HTTP:    &http.Client{Timeout: 15 * time.Second},
	}
}

// apiError is a refusal the server explained with a code (and, for
// "invalid", the fields it refused). Only the code and field names are kept,
// never the server's free text. A coded 404 still counts as not found.
type apiError struct {
	path   string // what was read, as errors name it
	status int
	code   string
	fields []string
}

func (e *apiError) Error() string {
	msg := fmt.Sprintf("%s returned HTTP %d: %s", e.path, e.status, e.code)
	if len(e.fields) > 0 {
		msg += " (fields: " + strings.Join(e.fields, ", ") + ")"
	}
	return msg
}

func (e *apiError) Is(target error) bool {
	return target == errNotFound && e.status == http.StatusNotFound
}

func (c *Client) get(ctx context.Context, path string, out any) error {
	return c.do(ctx, http.MethodGet, path, nil, out)
}

// getNamed is get with errors that call the resource name rather than its
// path: a Books route's path says accountant, which is not product copy
// (U-27 Q6), and the error reaches the owner in a tool result.
func (c *Client) getNamed(ctx context.Context, path, name string, out any) error {
	return c.doNamed(ctx, http.MethodGet, path, name, nil, out)
}

// do sends one request with the connect key. body, when non-nil, is sent as
// JSON. A 403 is told apart by its code: permission_required (CD5: the owner
// has not ticked this write for the device) and read_only (a write the key
// can never make) are their own errors; any other 401/403 means the key.
func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	return c.doNamed(ctx, method, path, path, body, out)
}

// doNamed is do with name, not path, in its errors (see getNamed).
func (c *Client) doNamed(ctx context.Context, method, path, name string, body, out any) error {
	return c.doIdem(ctx, method, path, name, body, "", out)
}

// doIdem is doNamed with an Idempotency-Key header when idemKey is set
// (CC2-3: the server answers a replay with the first result).
func (c *Client) doIdem(ctx context.Context, method, path, name string, body any, idemKey string, out any) error {
	var rd io.Reader
	ctype := ""
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd, ctype = bytes.NewReader(b), "application/json"
	}
	return c.send(ctx, method, path, name, rd, ctype, idemKey, out)
}

// send makes one request with body rd of type ctype and reads the answer
// into out, mapping the server's refusals to errors.
func (c *Client) send(ctx context.Context, method, path, name string, rd io.Reader, ctype, idemKey string, out any) error {
	// SC-E9: every company request goes out here (do, doNamed, doIdem and
	// the receipt upload), so local-only mode is checked here.
	if err := localonly.Check("company"); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	req.Header.Set("Accept", "application/json")
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("could not reach %s: %w", c.BaseURL, err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode == http.StatusPaymentRequired {
		if err := limits.RefusalError(c.BaseURL, respBody); err != nil {
			return err
		}
	}
	switch {
	case resp.StatusCode == http.StatusForbidden:
		var e struct {
			Code       string `json:"code"`
			Permission string `json:"permission"`
		}
		_ = json.Unmarshal(respBody, &e)
		switch e.Code {
		case "permission_required":
			return &PermissionError{Permission: e.Permission}
		case "read_only":
			return ErrReadOnly
		case "not_manual":
			return ErrNotManual
		case "vat_not_allowed":
			return ErrVATNotAllowed
		}
		return ErrUnauthorized
	case resp.StatusCode == http.StatusUnauthorized:
		return ErrUnauthorized
	case resp.StatusCode >= 300:
		var e struct {
			Error  string            `json:"error"`
			Code   string            `json:"code"`
			Fields map[string]string `json:"fields"`
		}
		_ = json.Unmarshal(respBody, &e)
		switch {
		case resp.StatusCode == http.StatusNotFound && e.Code == "not_enabled":
			return notEnabledError(e.Error)
		case resp.StatusCode == http.StatusConflict && e.Code == "idempotency_in_progress":
			return ErrIdempotencyInProgress
		case e.Code != "":
			fields := make([]string, 0, len(e.Fields))
			for f := range e.Fields {
				fields = append(fields, f)
			}
			sort.Strings(fields)
			return &apiError{path: name, status: resp.StatusCode, code: e.Code, fields: fields}
		case resp.StatusCode == http.StatusNotFound:
			return errNotFound
		}
		return fmt.Errorf("%s returned HTTP %d", name, resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(respBody, out); err != nil {
		return fmt.Errorf("%s: invalid JSON: %w", name, err)
	}
	return nil
}

// Deadlines reads the company's filing deadlines (Companies House, cached by
// the server; accountant AC2). The server's JSON is passed through.
func (c *Client) Deadlines(ctx context.Context, companyID string) (json.RawMessage, error) {
	var raw json.RawMessage
	if err := c.getNamed(ctx, "/api/ai-native-companies/"+url.PathEscape(companyID)+"/accountant/deadlines", "the Books deadlines", &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// Ledger reads one page of the company's bookkeeping ledger, newest first,
// filtered by q (from, to, category, direction, limit, before). The server's
// JSON is passed through; amounts are integer pence.
func (c *Client) Ledger(ctx context.Context, companyID string, q url.Values) (json.RawMessage, error) {
	path := "/api/ai-native-companies/" + url.PathEscape(companyID) + "/accountant/ledger"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var raw json.RawMessage
	if err := c.getNamed(ctx, path, "the Books ledger", &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// Summary reads the company's monthly in/out totals for the last months UTC
// calendar months, oldest first (accountant summary route). The server's JSON
// is passed through; amounts are integer pence.
func (c *Client) Summary(ctx context.Context, companyID string, months int) (json.RawMessage, error) {
	path := "/api/ai-native-companies/" + url.PathEscape(companyID) + "/accountant/summary?" +
		url.Values{"months": {fmt.Sprint(months)}}.Encode()
	var raw json.RawMessage
	if err := c.get(ctx, path, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// MovingIn reads the moving-in checklist (0.2.17 B3): {verified, checklist:
// [{key, done}]}, keys year_end, last_accounts, vat_quarters,
// opening_balances, bank_csv. Read-only; not_enabled while the bookkeeping
// assistant is off.
func (c *Client) MovingIn(ctx context.Context, companyID string) (json.RawMessage, error) {
	var raw json.RawMessage
	if err := c.getNamed(ctx, "/api/ai-native-companies/"+url.PathEscape(companyID)+"/accountant/moving-in", "the Books moving-in checklist", &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// OpeningBalances reads the opening balances (0.2.17 B3): {as_of, lines:
// [{account, debit_pence, credit_pence}], debit_pence, credit_pence,
// accounts: [{key, label, side}]}; as_of "" and no lines when none are set.
func (c *Client) OpeningBalances(ctx context.Context, companyID string) (json.RawMessage, error) {
	var raw json.RawMessage
	if err := c.getNamed(ctx, "/api/ai-native-companies/"+url.PathEscape(companyID)+"/accountant/opening-balances", "the Books opening balances", &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// progressEvent is the provisioning envelope the company GET replays; it is
// folded into the activity list so the view shows a build in flight.
type progressEvent struct {
	Stage      string    `json:"stage"`
	Status     string    `json:"status"`
	Message    string    `json:"message"`
	ServiceKey string    `json:"service_key"`
	OccurredAt time.Time `json:"occurred_at"`
}

// Fetch reads the whole company. The company record itself is required;
// every other resource is best-effort — a failure there is recorded in
// Link.LastError and the snapshot still carries what did load, so one broken
// endpoint never blanks the view. An authorization failure anywhere is
// returned as ErrUnauthorized, because it means the key, not the endpoint.
func (c *Client) Fetch(ctx context.Context, companyID string) (*msg.CompanySnapshot, error) {
	base := "/api/ai-native-companies/" + url.PathEscape(companyID) // one path segment (ledger 174 T1)
	var head struct {
		Company msg.CompanyInfo `json:"company"`
		Events  []progressEvent `json:"events"`
	}
	if err := c.get(ctx, base, &head); err != nil {
		if errors.Is(err, errNotFound) {
			return nil, ErrUnauthorized
		}
		return nil, err
	}
	snap := &msg.CompanySnapshot{Company: head.Company, FetchedAt: time.Now().UTC()}
	snap.Company.ServerURL = c.BaseURL
	if snap.Company.FQDN != "" {
		snap.Company.SiteURL = "https://" + snap.Company.FQDN
	}
	for _, ev := range head.Events {
		summary := ev.Message
		if summary == "" {
			summary = ev.Stage
		}
		if ev.ServiceKey != "" {
			summary = ev.ServiceKey + ": " + summary
		}
		snap.Activity = append(snap.Activity, msg.CompanyActivity{
			Kind: "progress", Action: ev.Stage, Status: ev.Status, Summary: summary, OccurredAt: ev.OccurredAt,
		})
	}

	var firstErr error
	note := func(err error) error {
		if err == nil || errors.Is(err, errNotFound) {
			return nil
		}
		if errors.Is(err, ErrUnauthorized) {
			return err
		}
		if firstErr == nil {
			firstErr = err
		}
		return nil
	}

	var orders struct {
		Orders []msg.CompanyOrder `json:"orders"`
	}
	if err := note(c.get(ctx, base+"/orders", &orders)); err != nil {
		return nil, err
	}
	snap.Orders = orders.Orders

	var enquiries struct {
		Enquiries []msg.CompanyEnquiry `json:"enquiries"`
	}
	if err := note(c.get(ctx, base+"/enquiries", &enquiries)); err != nil {
		return nil, err
	}
	snap.Enquiries = enquiries.Enquiries

	var email struct {
		Email *msg.CompanyEmail `json:"email"`
	}
	if err := note(c.get(ctx, base+"/email", &email)); err != nil {
		return nil, err
	}
	snap.Email = email.Email

	var phone map[string]any
	if err := note(c.get(ctx, base+"/phone", &phone)); err != nil {
		return nil, err
	}
	snap.Phone = pickPhone(phone)

	var services struct {
		Services []msg.CompanyService `json:"services"`
	}
	if err := note(c.get(ctx, base+"/services", &services)); err != nil {
		return nil, err
	}
	snap.Services = services.Services

	var channels struct {
		Channels []msg.CompanyChannel `json:"channels"`
	}
	if err := note(c.get(ctx, base+"/channels", &channels)); err != nil {
		return nil, err
	}
	snap.Channels = channels.Channels

	// The key's own permissions (CD5). Best-effort like the resources above;
	// a server without the route leaves them absent.
	var perms Permissions
	if err := c.get(ctx, "/api/ai-native-companies/"+url.PathEscape(companyID)+"/connect/permissions", &perms); err == nil {
		list := perms.List
		if list == nil {
			list = []string{}
		}
		snap.Permissions = &list
		snap.PermissionsExpireAt = perms.ExpireAt
	} else if err := note(err); err != nil {
		return nil, err
	}

	books, err := c.fetchBooks(ctx, companyID, note)
	if err != nil {
		return nil, err
	}
	snap.Books = books

	snap.Link.Connected = true
	snap.Link.LastFetch = snap.FetchedAt
	if firstErr != nil {
		snap.Link.LastError = firstErr.Error()
	}
	return snap, nil
}

// booksLedgerPage and booksSummaryMonths size the snapshot's Books read (S2.4).
const (
	booksLedgerPage    = 20
	booksSummaryMonths = 6
)

// fetchBooks reads the Books tab's data for the snapshot, best-effort like the
// other resources (note records a failure; only ErrUnauthorized is returned).
// not_enabled is a state, not an error. Errors name the resource, never the
// route's path (U-27 Q6). It returns nil when the server has none of the routes.
func (c *Client) fetchBooks(ctx context.Context, companyID string, note func(error) error) (*msg.CompanyBooks, error) {
	base := "/api/ai-native-companies/" + url.PathEscape(companyID) + "/accountant"
	read := func(path, name string) (json.RawMessage, bool, error) {
		var raw json.RawMessage
		err := c.getNamed(ctx, base+path, name, &raw)
		switch {
		case err == nil:
			return raw, false, nil
		case errors.Is(err, ErrNotEnabled):
			return nil, true, nil
		}
		return nil, false, note(err)
	}
	books := &msg.CompanyBooks{}
	found := false
	deadlines, _, err := read("/deadlines", "the Books deadlines")
	if err != nil {
		return nil, err
	}
	if deadlines != nil {
		books.Deadlines, found = deadlines, true
	}
	ledger, off, err := read("/ledger?"+url.Values{"limit": {fmt.Sprint(booksLedgerPage)}}.Encode(), "the Books ledger")
	if err != nil {
		return nil, err
	}
	if off {
		found = true
	}
	if ledger != nil {
		books.Enabled, books.Ledger, found = true, ledger, true
		summary, _, err := read("/summary?"+url.Values{"months": {fmt.Sprint(booksSummaryMonths)}}.Encode(), "the Books summary")
		if err != nil {
			return nil, err
		}
		books.Summary = summary
	}
	if !found {
		return nil, nil
	}
	return books, nil
}

// pickPhone reads the few fields the view shows out of the phone reply,
// whatever envelope it arrived in ({"phone": {...}} or the object itself).
func pickPhone(raw map[string]any) *msg.CompanyPhone {
	if len(raw) == 0 {
		return nil
	}
	if inner, ok := raw["phone"].(map[string]any); ok {
		raw = inner
	}
	if len(raw) == 0 {
		return nil
	}
	str := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := raw[k].(string); ok && strings.TrimSpace(v) != "" {
				return v
			}
		}
		return ""
	}
	out := &msg.CompanyPhone{
		Number:  str("e164", "phone_number", "number", "friendly_name"),
		State:   str("state", "status", "lifecycle_state"),
		Message: str("status_message", "message", "next_action"),
	}
	if out.Number == "" && out.State == "" && out.Message == "" {
		return nil
	}
	return out
}
