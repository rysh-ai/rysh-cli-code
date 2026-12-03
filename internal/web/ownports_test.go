// SPDX-License-Identifier: Apache-2.0

package web

import (
	"fmt"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/ownports"
)

// Design 120 B-4: both web doors are the session's own listeners while they
// are open, so rysh browsers refuse them; closing a door releases its port.
func TestWebDoorsRegisterOwnPorts(t *testing.T) {
	nc := startInProcessNATS(t)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	private, shared := freePort(t), freePort(t)
	creds, err := SaveCredentials(t.TempDir(), "halil", "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(private, "own-ports", pub, nc, pub.Codecs())
	s.SetHost("127.0.0.1")
	s.SetCredentials(creds)
	if err := s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_ = s.Stop()
		}
	})
	waitForHTTP(t, fmt.Sprintf("http://127.0.0.1:%d/health", private))
	if !ownports.Has(private) {
		t.Fatalf("private door :%d not registered as an own listener", private)
	}
	if err := s.StartShared("127.0.0.1", shared); err != nil {
		t.Fatalf("StartShared: %v", err)
	}
	if !ownports.Has(shared) {
		t.Fatalf("shared door :%d not registered as an own listener", shared)
	}
	if err := s.StopShared(); err != nil {
		t.Fatal(err)
	}
	if ownports.Has(shared) {
		t.Fatalf("shared door :%d still registered after StopShared", shared)
	}
	shared = freePort(t)
	if err := s.StartShared("127.0.0.1", shared); err != nil {
		t.Fatalf("StartShared again: %v", err)
	}
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	stopped = true
	if ownports.Has(private) || ownports.Has(shared) {
		t.Fatalf("doors still registered after Stop: %v", ownports.Ports())
	}
}
