// SPDX-License-Identifier: Apache-2.0

package meeting

import (
	"net/http"
	"testing"
	"time"
)

// Close returns only after each bot's loop has stopped. The loop reads
// http.DefaultTransport on every poll (keyTransport); a caller that changes
// it after Close (a test's cleanup, the daemon's shutdown) must not race with
// a loop Close left running. Run with -race: the loop here polls every
// millisecond, so a Close that does not wait is caught.
func TestManagerCloseWaitsForBotLoops(t *testing.T) {
	old := botPollEvery
	botPollEvery = time.Millisecond
	t.Cleanup(func() { botPollEvery = old })
	fakeRecall(t)
	for i := 0; i < 10; i++ {
		m := NewManager()
		a := register(t, m, Command{PaneID: "p1", URL: meetA})
		if r := m.Do(recallJoin(meetA, a.ID), recallKeys, noopExec); r.Error != "" {
			t.Fatalf("join: %+v", r)
		}
		time.Sleep(20 * time.Millisecond)
		m.Close()
		cur := http.DefaultTransport
		http.DefaultTransport = nil
		http.DefaultTransport = cur
	}
}
