// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"testing"
	"time"
)

// BG go-live S4: while the hosted client waits out a full sandbox host it says so on stderr
// (stdout stays the answer, e.g. --json), once per wait.
func TestCapacityNoticeSaysWhatItWaitsFor(t *testing.T) {
	var b bytes.Buffer
	n := capacityNotice(&b)
	n(1, 3, 60*time.Second)
	n(2, 3, 7*time.Second)
	want := "no sandbox host has room right now; trying again in 1m0s (retry 1 of 3)\n" +
		"no sandbox host has room right now; trying again in 7s (retry 2 of 3)\n"
	if b.String() != want {
		t.Fatalf("got %q, want %q", b.String(), want)
	}
}
