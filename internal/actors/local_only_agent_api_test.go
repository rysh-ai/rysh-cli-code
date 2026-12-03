// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// cli-batch-2 (SC-E9 x SC-C3): the agent API posts each answer back to the
// rysh server with its own request, so it carries its own local-only gate. In
// local-only mode no answer reaches the server.
func TestLocalOnlyStopsTheAgentAPIResultPost(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
	}))
	defer srv.Close()
	localonly.Set(true)
	t.Cleanup(func() { localonly.Set(false) })

	c := agentAPIResultsClient{URL: srv.URL, APIKey: "k", WorkspaceID: "ws1"}
	if err := c.post(context.Background(), pwaDaemon, agentAPIAnswer{OK: true, Status: "done"}); err == nil {
		t.Error("the result post went ahead in local-only mode")
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("the server got %d request(s) in local-only mode", n)
	}
}
