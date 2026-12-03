// SPDX-License-Identifier: Apache-2.0

package bus

import (
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// The daemon's in-process dial (bus.go) goes through embeddedConnectOptions,
// which the bustoken guard allow-lists by name (qa F2 v0.2.18; security-lead
// ledger 299 BG-2). This is what makes that safe: the helper's options carry
// the bus token and the in-process server they were given.
func TestEmbeddedConnectOptionsCarryTheTokenAndServer(t *testing.T) {
	ns, err := server.NewServer(&server.Options{DontListen: true, NoLog: true, NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}
	o := nats.GetDefaultOptions()
	for _, opt := range embeddedConnectOptions(ns, "bus-tok") {
		if err := opt(&o); err != nil {
			t.Fatal(err)
		}
	}
	if o.Token != "bus-tok" {
		t.Fatalf("embeddedConnectOptions does not set the bus token")
	}
	if o.InProcessServer != ns {
		t.Fatalf("embeddedConnectOptions does not set the in-process server")
	}
}
