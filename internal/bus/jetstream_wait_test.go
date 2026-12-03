// SPDX-License-Identifier: Apache-2.0

package bus

import (
	"testing"
	"time"
)

// C6 B9 (qa, sbx-kvm, 11-12): on a starved sandbox guest the daemon that owns
// the embedded server died at boot on "create rysh-panes-work KV: context
// deadline exceeded" - nats.go's 5 s JetStream API wait. The owner gets the
// attaching client's wait; a healthy host never comes near it.
func TestEmbeddedOwnerGetsTheLongJetStreamWait(t *testing.T) {
	if w := jetStreamAPIWait(false, true); w < 20*time.Second {
		t.Fatalf("embedded owner JetStream wait %v, want >= 20s", w)
	}
	if w := jetStreamAPIWait(true, false); w != attachAPIWait {
		t.Fatalf("attach JetStream wait %v, want %v", w, attachAPIWait)
	}
}
