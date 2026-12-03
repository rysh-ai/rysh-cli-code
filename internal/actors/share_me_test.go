// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// SC-C4 part C: the daemon's own user id on the server is fetched once per
// upstream (off the caller's thread), cached, and retried after a failure
// only once the retry window has passed.
func TestMyUserIDIsFetchedOnceAndCached(t *testing.T) {
	var calls atomic.Int64
	fail := atomic.Bool{}
	old, oldWait := fetchMyUserID, meRetryAfter
	fetchMyUserID = func(config.Config) (string, error) {
		calls.Add(1)
		if fail.Load() {
			return "", errors.New("offline")
		}
		return "u-me", nil
	}
	meRetryAfter = 50 * time.Millisecond
	t.Cleanup(func() { fetchMyUserID, meRetryAfter = old, oldWait })
	up := config.UpstreamConfig{URL: "https://rysh.example/" + t.Name(), Workspace: "ws1"}

	waitFor := func(want string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for myUserID(up) != want {
			if time.Now().After(deadline) {
				t.Fatalf("myUserID never became %q", want)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitFor("u-me")
	for i := 0; i < 5; i++ {
		_ = myUserID(up)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("fetched %d times, want once", n)
	}

	// A failing upstream is retried, but not on every call.
	calls.Store(0)
	fail.Store(true)
	other := config.UpstreamConfig{URL: "https://rysh.example/other-" + t.Name(), Workspace: "ws1"}
	_ = myUserID(other)
	time.Sleep(20 * time.Millisecond) // the first (failing) fetch has finished
	for i := 0; i < 20; i++ {
		_ = myUserID(other)
	}
	time.Sleep(20 * time.Millisecond)
	if n := calls.Load(); n != 1 {
		t.Fatalf("a failing fetch ran %d times inside the retry window, want 1", n)
	}
	fail.Store(false)
	time.Sleep(60 * time.Millisecond)
	deadline := time.Now().Add(3 * time.Second)
	for myUserID(other) != "u-me" {
		if time.Now().After(deadline) {
			t.Fatal("no retry after the window")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
