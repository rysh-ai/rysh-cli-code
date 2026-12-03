// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

// C6 runs 4b/4c (sbx-kvm, 11-12): on a starved sandbox guest a one-shot
// `rysh prompt` gave up on the session NATS after 3 s ("read tcp ...: i/o
// timeout") and the prompt never reached the agent. A one-shot command still
// fails fast on a dead session (connection refused returns at once); the bound
// only matters for a live daemon that is slow to answer.
func TestOneShotDialAllowsASlowHost(t *testing.T) {
	o := nats.GetDefaultOptions()
	for _, opt := range oneShotDialOptions() {
		if err := opt(&o); err != nil {
			t.Fatal(err)
		}
	}
	if o.Timeout < 10*time.Second {
		t.Fatalf("one-shot dial timeout %v, want >= 10s", o.Timeout)
	}
	if o.MaxReconnect != 0 {
		t.Fatalf("one-shot dial reconnects %d, want 0 (fail fast)", o.MaxReconnect)
	}
}
