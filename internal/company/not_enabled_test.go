// SPDX-License-Identifier: Apache-2.0

package company

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The server answers 404 {code:"not_enabled"} for five different things that
// are off: Books itself, receipts, year totals, the VAT draft and the annual
// draft (rysh-server accountant_handler.go). Only Books off may say "turn on
// the bookkeeping assistant"; the others carry the server's own words (CC2-3:
// a receipts-off dev server told desktop to turn on Books, which was on).
// The words are the client's own copies of the server's; unknown text stays
// ErrBooksNotEnabled, as before.
func TestNotEnabledNamesWhatIsOff(t *testing.T) {
	text := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": text, "code": "not_enabled"})
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "rysh_key")
	ctx := context.Background()

	text = "receipts are not available on this server"
	_, err := c.AddReceipt(ctx, "c1", "e1", "r.pdf", []byte("%PDF-1.4"), "idem-1")
	if !errors.Is(err, ErrReceiptsNotEnabled) || errors.Is(err, ErrBooksNotEnabled) || err.Error() != text {
		t.Fatalf("receipts off = %v; want ErrReceiptsNotEnabled with the server's words, not ErrBooksNotEnabled", err)
	}
	if !errors.Is(err, ErrNotEnabled) {
		t.Fatalf("receipts off is still a not-enabled state: %v", err)
	}

	for _, feature := range []string{"year totals are not available", "the VAT return draft is not available",
		"the annual accounts draft is not available", "the company registers are not enabled"} {
		text = feature
		var out json.RawMessage
		err = c.get(ctx, "/api/ai-native-companies/c1/accountant/feature", &out)
		if errors.Is(err, ErrBooksNotEnabled) || errors.Is(err, ErrReceiptsNotEnabled) || !errors.Is(err, ErrNotEnabled) || err.Error() != feature {
			t.Errorf("%q off = %v; want a not-enabled error with the server's words", feature, err)
		}
	}

	// Books off, and an older server's wording: ErrBooksNotEnabled as before.
	for _, books := range []string{"the bookkeeping assistant is not enabled", "not enabled", ""} {
		text = books
		var out json.RawMessage
		if err = c.get(ctx, "/api/ai-native-companies/c1/accountant/ledger", &out); !errors.Is(err, ErrBooksNotEnabled) || !errors.Is(err, ErrNotEnabled) {
			t.Errorf("books off (%q) = %v; want ErrBooksNotEnabled", books, err)
		}
	}
}
