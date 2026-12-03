// SPDX-License-Identifier: Apache-2.0

package hosted

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// cli-batch-1 (SC-E9 x BP; security-lead ledger 434): SandboxSeed builds its
// own PUT instead of going through c.do, so it needs its own local-only gate.
// In local-only mode a boat move must not upload the work tree: no request
// reaches the server and not one byte of the body is read.
func TestLocalOnlyStopsTheSeedUpload(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
	}))
	defer srv.Close()
	localonly.Set(true)
	t.Cleanup(func() { localonly.Set(false) })

	body := &countingReader{}
	c := &Client{Conn: Conn{URL: srv.URL, APIKey: "k", WorkspaceID: "ws1"}}
	if _, err := c.SandboxSeed(context.Background(), "aaaa000000000001", 1, "move-abc", body); err == nil {
		t.Error("SandboxSeed went ahead in local-only mode")
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("the server got %d request(s) in local-only mode", n)
	}
	if body.read != 0 {
		t.Errorf("%d byte(s) of the seed were read in local-only mode", body.read)
	}
}

// countingReader is a 1 MiB body that counts what is read from it.
type countingReader struct{ read int }

func (r *countingReader) Read(p []byte) (int, error) {
	if r.read >= 1<<20 {
		return 0, io.EOF
	}
	for i := range p {
		p[i] = 'x'
	}
	r.read += len(p)
	return len(p), nil
}
