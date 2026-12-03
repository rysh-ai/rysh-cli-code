// SPDX-License-Identifier: Apache-2.0

package bus

import (
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/ownports"
)

// Design 120 B-4: the embedded bus port is one of the session's own
// listeners while it is up, so rysh browsers refuse it.
func TestEmbeddedBusRegistersOwnPort(t *testing.T) {
	tokenHome(t)
	b, err := New(Config{Mode: "embedded", Port: 0, SessionName: "s", DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	port := b.ClientPort()
	if port == 0 || !ownports.Has(port) {
		b.Close()
		t.Fatalf("bus port %d not registered as an own listener", port)
	}
	b.Close()
	if ownports.Has(port) {
		t.Fatalf("bus port %d still registered after Close", port)
	}
}
