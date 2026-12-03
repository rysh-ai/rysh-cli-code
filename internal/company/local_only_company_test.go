// SPDX-License-Identifier: Apache-2.0

package company

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// cli-batch-2 (SC-E9 x CC2-3): CC2-3 moved the company client's request into
// send (shared by do, doIdem and the receipt upload), so the local-only gate
// sits there. In local-only mode neither a Books write nor a receipt upload
// reaches the server.
func TestLocalOnlyStopsCompanyWritesAndReceipts(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
	}))
	defer srv.Close()
	localonly.Set(true)
	t.Cleanup(func() { localonly.Set(false) })

	c := NewClient(srv.URL, "k")
	if _, err := c.CreateLedgerEntry(context.Background(), "co-1", msg.CompanyLedgerEntry{}, "idem-1"); err == nil {
		t.Error("CreateLedgerEntry went ahead in local-only mode")
	}
	if _, err := c.AddReceipt(context.Background(), "co-1", "e-1", "r.pdf", []byte("receipt"), "idem-2"); err == nil {
		t.Error("AddReceipt went ahead in local-only mode")
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("the server got %d request(s) in local-only mode", n)
	}
}
