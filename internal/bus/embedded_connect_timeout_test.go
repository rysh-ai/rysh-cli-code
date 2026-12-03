// SPDX-License-Identifier: Apache-2.0

package bus

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

// C6 run 4e (sbx-kvm, 11-12): on a starved sandbox guest the daemon's
// in-process connect overran nats.go's default 2 s ("connect to embedded NATS:
// read pipe: i/o timeout") and the work session died at boot. The connect is
// to a server in the same process, so a long bound costs nothing when healthy.
func TestEmbeddedConnectAllowsASlowHost(t *testing.T) {
	o := nats.GetDefaultOptions()
	for _, opt := range embeddedConnectOptions(nil, "tok") {
		if err := opt(&o); err != nil {
			t.Fatal(err)
		}
	}
	if o.Timeout < 30*time.Second {
		t.Fatalf("in-process connect timeout %v, want >= 30s", o.Timeout)
	}
	if o.Token != "tok" {
		t.Fatalf("token option lost")
	}
}
