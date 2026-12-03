// SPDX-License-Identifier: Apache-2.0

package needsyou

import (
	"context"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// cli-batch-1 (SC-E9 x PWA C1): local-only mode stops the account push on
// every path, including `notify test`, whose Probe calls sendCounted directly
// and so never passes through Send.
func TestLocalOnlyStopsTheAccountPushProbeToo(t *testing.T) {
	srv, bodies, _ := notifyServer(t, "n-lo")
	localonly.Set(true)
	t.Cleanup(func() { localonly.Set(false) })
	s := NewAccountPushSink(PushConn{URL: srv.URL, APIKey: "k", WorkspaceID: "ws1"}, testDaemonID, NewWaits())

	if err := s.Send(context.Background(), Alert{PaneID: "pane-a", Reason: "approval"}); err == nil {
		t.Error("Send went out in local-only mode")
	}
	line, ok := Probe(context.Background(), s, Alert{PaneID: "pane-a", Reason: "approval"})
	if ok || !strings.Contains(line, "FAILED") {
		t.Errorf("Probe in local-only mode = %q, %v; want a FAILED line", line, ok)
	}
	if len(*bodies) != 0 {
		t.Fatalf("the server got %d request(s) in local-only mode", len(*bodies))
	}
}
