// SPDX-License-Identifier: Apache-2.0

package channels

// ASSIST-HOSTED c (design 144 D9, catch-up): Socket Mode keeps no backlog, so
// a direct message that arrived while the adapter was stopped (an asleep
// assistant the server woke for exactly that message) is never delivered.
// The adapter keeps a cursor per DM channel (the newest ts it handled) in
// .rysh/channel-state and, on every connect, reads the bot's DM histories
// after it (at most slackCatchUpMax per channel) through the same filters as
// a live message. A first start with no cursor only records where it starts.

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/channels/fakeplatform"
)

const catchUpBot, catchUpApp = "bot-catchup-synthetic", "xapp-catchup-synthetic"

func startCatchUpSlack(t *testing.T, fake *fakeplatform.Slack) *SlackAdapter {
	t.Helper()
	cfg := channelsSlackCfg(fake.URL())
	cfg.BotToken, cfg.AppToken = catchUpBot, catchUpApp
	a := NewSlackAdapter(cfg)
	if err := a.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return a
}

// slackTexts collects inbound texts until none arrives for quiet.
func slackTexts(a *SlackAdapter, quiet time.Duration) []string {
	var got []string
	for {
		select {
		case m := <-a.InboundCh():
			got = append(got, m.Content)
		case <-time.After(quiet):
			return got
		}
	}
}

func TestSlackCatchesUpDirectMessagesThatArrivedWhileStopped(t *testing.T) {
	fake := fakeplatform.NewSlack(catchUpBot, catchUpApp)
	defer fake.Close()
	t.Chdir(t.TempDir())
	fake.StoreDM("UOWNER0001", "before-first-start")

	a := startCatchUpSlack(t, fake)
	fake.PushDM("UOWNER0001", "while-running")
	if got := slackTexts(a, 2*time.Second); strings.Join(got, ",") != "while-running" {
		t.Fatalf("first run got %v, want only the live message (no cursor yet: nothing older is replayed)", got)
	}
	_ = a.Stop()

	fake.StoreDM("UOWNER0001", "while-asleep")
	fake.StoreBotDM("UOWNER0001", "the bot's own earlier reply")
	b := startCatchUpSlack(t, fake)
	defer b.Stop()
	got := slackTexts(b, 2*time.Second)
	if strings.Join(got, ",") != "while-asleep" {
		t.Fatalf("after the restart got %v, want exactly the owner's message that arrived while stopped", got)
	}
}

func TestSlackCatchUpDeliversAMessageOnceWhenTheSocketAlsoBringsIt(t *testing.T) {
	fake := fakeplatform.NewSlack(catchUpBot, catchUpApp)
	defer fake.Close()
	t.Chdir(t.TempDir())
	a := startCatchUpSlack(t, fake)
	fake.PushDM("UOWNER0001", "first")
	if got := slackTexts(a, 1500*time.Millisecond); len(got) != 1 {
		t.Fatalf("first run got %v", got)
	}
	_ = a.Stop()
	// Only in the history, then in the history and queued for the next
	// socket: both paths bring the second one.
	fake.StoreDM("UOWNER0001", "history-only")
	fake.PushDM("UOWNER0001", "both-ways")
	b := startCatchUpSlack(t, fake)
	defer b.Stop()
	if got := slackTexts(b, 2*time.Second); strings.Join(got, ",") != "history-only,both-ways" {
		t.Fatalf("got %v, want each message exactly once, in order", got)
	}
}

func TestSlackCatchUpIsBounded(t *testing.T) {
	fake := fakeplatform.NewSlack(catchUpBot, catchUpApp)
	defer fake.Close()
	t.Chdir(t.TempDir())
	a := startCatchUpSlack(t, fake)
	fake.PushDM("UOWNER0001", "seen")
	slackTexts(a, 1500*time.Millisecond)
	_ = a.Stop()
	for i := 1; i <= slackCatchUpMax+10; i++ {
		fake.StoreDM("UOWNER0001", fmt.Sprintf("m%03d", i))
	}
	b := startCatchUpSlack(t, fake)
	defer b.Stop()
	got := slackTexts(b, 3*time.Second)
	if len(got) != slackCatchUpMax || got[0] != "m011" || got[len(got)-1] != fmt.Sprintf("m%03d", slackCatchUpMax+10) {
		t.Fatalf("catch-up of %d waiting messages gave %d (%v .. %v), want the newest %d oldest first",
			slackCatchUpMax+10, len(got), catchUpFirst(got), catchUpLast(got), slackCatchUpMax)
	}
}

// security-lead-rysh-code row 16118 (cli): a caught-up DM takes the live
// path (the same metadata the humanoid's pairing gate reads), the cap skips
// older messages for good, and the cursor file is private with no text or
// token in it.

func TestSlackCatchUpGivesTheSameMessageShapeAsALiveOne(t *testing.T) {
	fake := fakeplatform.NewSlack(catchUpBot, catchUpApp)
	defer fake.Close()
	t.Chdir(t.TempDir())
	a := startCatchUpSlack(t, fake)
	fake.PushDM("UOWNER0001", "live")
	var live InboundMessage
	select {
	case live = <-a.InboundCh():
	case <-time.After(5 * time.Second):
		t.Fatal("no live message")
	}
	_ = a.Stop()
	fake.StoreDM("UOWNER0001", "caught-up")
	b := startCatchUpSlack(t, fake)
	defer b.Stop()
	var up InboundMessage
	select {
	case up = <-b.InboundCh():
	case <-time.After(5 * time.Second):
		t.Fatal("no caught-up message")
	}
	if up.SenderID != live.SenderID || up.SenderName != live.SenderName || up.Content != "caught-up" {
		t.Fatalf("caught-up %+v, live %+v: want the same sender fields", up, live)
	}
	for k, v := range live.Metadata {
		if k == "ts" || k == "thread_ts" {
			continue
		}
		if up.Metadata[k] != v {
			t.Fatalf("caught-up metadata %v, live %v: %s differs (the gates read these)", up.Metadata, live.Metadata, k)
		}
	}
	if len(up.Metadata) != len(live.Metadata) {
		t.Fatalf("caught-up metadata %v, live %v: want the same keys", up.Metadata, live.Metadata)
	}
}

func TestSlackCatchUpSkipsOlderMessagesForGood(t *testing.T) {
	fake := fakeplatform.NewSlack(catchUpBot, catchUpApp)
	defer fake.Close()
	t.Chdir(t.TempDir())
	a := startCatchUpSlack(t, fake)
	fake.PushDM("UOWNER0001", "seen")
	slackTexts(a, 1500*time.Millisecond)
	_ = a.Stop()
	for i := 1; i <= slackCatchUpMax+5; i++ {
		fake.StoreDM("UOWNER0001", fmt.Sprintf("m%03d", i))
	}
	b := startCatchUpSlack(t, fake)
	if got := slackTexts(b, 3*time.Second); len(got) != slackCatchUpMax {
		t.Fatalf("first catch-up gave %d, want %d", len(got), slackCatchUpMax)
	}
	_ = b.Stop()
	c := startCatchUpSlack(t, fake)
	defer c.Stop()
	if got := slackTexts(c, 1500*time.Millisecond); len(got) != 0 {
		t.Fatalf("a second start gave %v: messages over the cap must be skipped, not queued", got)
	}
}

func TestSlackCatchUpCursorIsPrivateAndHoldsNoMessage(t *testing.T) {
	fake := fakeplatform.NewSlack(catchUpBot, catchUpApp)
	defer fake.Close()
	t.Chdir(t.TempDir())
	a := startCatchUpSlack(t, fake)
	fake.PushDM("UOWNER0001", "text-SECRET-7Q")
	slackTexts(a, 1500*time.Millisecond)
	_ = a.Stop()
	checkCursorFile(t, ".rysh/channel-state/slack-cursor/*.json", "SECRET-7Q", catchUpBot, catchUpApp)
}

// Stop returns only after the adapter has stopped writing its state. A
// catch-up still running when Stop returned saved the cursor after the test
// had left its temp dir, so .rysh/channel-state/slack-cursor/ landed in the
// package dir (v0.2.33 release suite, race3/test3).
func TestSlackStopWaitsForTheCatchUpStateWrite(t *testing.T) {
	fake := fakeplatform.NewSlack(catchUpBot, catchUpApp)
	defer fake.Close()
	t.Chdir(t.TempDir())

	a := startCatchUpSlack(t, fake) // makes the cursor, so the next start catches up
	// A live message puts the DM channel in the cursor on the fake's clock;
	// with only the Base (now) a stored fake message would be older and skipped.
	fake.PushDM("UOWNER0001", "while-running")
	if got := slackTexts(a, 2*time.Second); strings.Join(got, ",") != "while-running" {
		t.Fatalf("first run got %v, want the live message", got)
	}
	_ = a.Stop()

	fake.StoreDM("UOWNER0001", "while-stopped")
	held, release := fake.HoldUsersInfo()
	defer release()
	b := startCatchUpSlack(t, fake)
	select {
	case <-held: // the catch-up is inside its user lookup, before its cursor write
	case <-time.After(10 * time.Second):
		_ = b.Stop()
		t.Fatal("the catch-up never looked up the sender")
	}

	stopped := make(chan struct{})
	go func() { _ = b.Stop(); close(stopped) }()
	after := t.TempDir()
	returned := false
	select {
	case <-stopped:
		returned = true
		t.Chdir(after) // Stop has returned: anything written from here on is a write after Stop
	case <-time.After(300 * time.Millisecond):
	}
	release()
	select {
	case <-stopped:
	case <-time.After(15 * time.Second):
		t.Fatal("Stop did not return after the held lookup was released")
	}
	if !returned {
		t.Chdir(after)
	}
	time.Sleep(500 * time.Millisecond)
	var late []string
	_ = filepath.WalkDir(after, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			late = append(late, strings.TrimPrefix(p, after+string(filepath.Separator)))
		}
		return nil
	})
	if len(late) > 0 {
		t.Fatalf("state written after Stop returned (outside the test's dir): %v", late)
	}
}

// security-lead-rysh-code 17148 CS-1: Stop's wait is bounded, so a catch-up
// still held past it must not write the cursor once Stop has returned.
func TestSlackCatchUpWritesNothingAfterStopGaveUpWaiting(t *testing.T) {
	fake := fakeplatform.NewSlack(catchUpBot, catchUpApp)
	defer fake.Close()
	t.Chdir(t.TempDir())

	a := startCatchUpSlack(t, fake)
	fake.PushDM("UOWNER0001", "while-running")
	if got := slackTexts(a, 2*time.Second); strings.Join(got, ",") != "while-running" {
		t.Fatalf("first run got %v, want the live message", got)
	}
	_ = a.Stop()

	fake.StoreDM("UOWNER0001", "while-stopped")
	held, release := fake.HoldUsersInfo()
	defer release()
	b := startCatchUpSlack(t, fake)
	select {
	case <-held:
	case <-time.After(10 * time.Second):
		_ = b.Stop()
		t.Fatal("the catch-up never looked up the sender")
	}
	b.mu.RLock()
	loop := b.loopDone
	b.mu.RUnlock()

	b.stopWait = 200 * time.Millisecond
	_ = b.Stop() // gives up waiting: the lookup is still held
	after := t.TempDir()
	t.Chdir(after)
	release()
	select {
	case <-loop:
	case <-time.After(15 * time.Second):
		t.Fatal("the catch-up did not end after the held lookup was released")
	}
	time.Sleep(300 * time.Millisecond)
	var late []string
	_ = filepath.WalkDir(after, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			late = append(late, strings.TrimPrefix(p, after+string(filepath.Separator)))
		}
		return nil
	})
	if len(late) > 0 {
		t.Fatalf("cursor written after Stop gave up waiting (outside the test's dir): %v", late)
	}
}
