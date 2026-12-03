// SPDX-License-Identifier: Apache-2.0

package taskboard

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// TB (row TB, out/cli-core-tb-api.md): the claim is atomic across goroutines
// AND connections (other processes), because it is a compare-and-swap on the
// task's KV revision.

func testServer(t *testing.T) string {
	t.Helper()
	srv, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true, JetStream: true, StoreDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(10 * time.Second) {
		t.Fatal("nats server not ready")
	}
	t.Cleanup(srv.Shutdown)
	return srv.ClientURL()
}

func openStore(t *testing.T, url string) *Store {
	t.Helper()
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(js, "dev")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The done-criterion: many agents race for each task; exactly one wins it.
func TestClaimRaceExactlyOneWinner(t *testing.T) {
	url := testServer(t)
	stores := []*Store{openStore(t, url), openStore(t, url), openStore(t, url), openStore(t, url)}
	const tasks, racers = 20, 48
	for i := 0; i < tasks; i++ {
		task, err := stores[0].Add(fmt.Sprintf("task %d", i), "", "user:lead")
		if err != nil {
			t.Fatal(err)
		}
		var wins atomic.Int32
		var winner atomic.Value
		var wg sync.WaitGroup
		start := make(chan struct{})
		for r := 0; r < racers; r++ {
			wg.Add(1)
			go func(r int) {
				defer wg.Done()
				<-start
				who := fmt.Sprintf("pane:agent-%02d", r)
				_, err := stores[r%len(stores)].Claim(task.ID, who)
				var ce *ClaimError
				switch {
				case err == nil:
					wins.Add(1)
					winner.Store(who)
				case errors.As(err, &ce):
					if ce.By == "" || ce.By == who {
						t.Errorf("loser %s told the task is held by %q", who, ce.By)
					}
				default:
					t.Errorf("claim: %v", err)
				}
			}(r)
		}
		close(start)
		wg.Wait()
		if n := wins.Load(); n != 1 {
			t.Fatalf("task %d: %d winners, want exactly 1", i, n)
		}
		got, _, err := stores[1].Get(task.ID)
		if err != nil || got.State != StateClaimed || got.ClaimedBy != winner.Load().(string) {
			t.Fatalf("task %d stored as %+v (%v), winner %v", i, got, err, winner.Load())
		}
	}
}

func TestClaimRules(t *testing.T) {
	s := openStore(t, testServer(t))
	task, err := s.Add("fix login", "ask @alice", "user:bob")
	if err != nil {
		t.Fatal(err)
	}
	if len(task.Mentions) != 1 || task.Mentions[0] != "alice" {
		t.Fatalf("mentions %v", task.Mentions)
	}
	if _, err := s.Claim(task.ID, "pane:a"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Claim(task.ID, "pane:a"); !errors.Is(err, ErrAlreadyYours) || got.ClaimedBy != "pane:a" {
		t.Fatalf("re-claiming your own claim must change nothing and say so: %v", err)
	}
	if _, err := s.Release(task.ID, "pane:b"); err == nil {
		t.Fatal("only the claimant may release")
	}
	if _, err := s.Done(task.ID, "pane:b"); err == nil {
		t.Fatal("only the claimant may finish")
	}
	// Hand-off: offered to one actor, who alone may claim it.
	if _, err := s.Offer(task.ID, "pane:a", "user:carol"); err != nil {
		t.Fatal(err)
	}
	var ce *ClaimError
	if _, err := s.Claim(task.ID, "pane:x"); !errors.As(err, &ce) || ce.OfferedTo != "user:carol" {
		t.Fatalf("an offered task must refuse others, naming who it is offered to: %v", err)
	}
	got, err := s.Claim(task.ID, "user:carol")
	if err != nil || got.State != StateClaimed || got.ClaimedBy != "user:carol" || got.OfferedTo != "" {
		t.Fatalf("offered claim: %+v %v", got, err)
	}
	if got, err = s.Done(task.ID, "user:carol"); err != nil || got.State != StateDone {
		t.Fatalf("done: %+v %v", got, err)
	}
	if _, err := s.Claim(task.ID, "pane:a"); err == nil {
		t.Fatal("a done task cannot be claimed")
	}
	if n := len(got.History); n != 5 {
		t.Fatalf("history %d events, want 5 (add, claim, offer, claim, done): %+v", n, got.History)
	}
	list, err := s.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("list %v %v", list, err)
	}
	if _, err := s.Claim("t-nope", "pane:a"); err == nil {
		t.Fatal("an unknown task must be an error")
	}
}

// Concurrent different operations on one task keep the store consistent:
// release, re-claim and offer by the claimant never lose an update.
func TestConcurrentClaimReleaseKeepsHistory(t *testing.T) {
	url := testServer(t)
	a, b := openStore(t, url), openStore(t, url)
	task, err := a.Add("t", "", "user:u")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var claims atomic.Int32
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := a
			if i%2 == 1 {
				s = b
			}
			who := fmt.Sprintf("pane:%d", i)
			if _, err := s.Claim(task.ID, who); err == nil {
				claims.Add(1)
				if _, err := s.Release(task.ID, who); err != nil {
					t.Errorf("release by the claimant: %v", err)
				}
			}
		}(i)
	}
	wg.Wait()
	got, _, err := a.Get(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	// history = add + one claim and one release per successful claim (cap 100).
	if want := 1 + 2*int(claims.Load()); len(got.History) != want {
		t.Fatalf("history %d, want %d (an update was lost)", len(got.History), want)
	}
}

func TestMentions(t *testing.T) {
	got := Mentions("ping @alice and @bob-2, not mail@example.com, @alice again, @@x")
	if fmt.Sprint(got) != "[alice bob-2]" {
		t.Fatalf("%v", got)
	}
}

// Every change by anyone reaches a watcher with the task's revision, which
// only grows (web's task_changed frame).
func TestWatchSeesEveryChangeWithGrowingRevision(t *testing.T) {
	url := testServer(t)
	a, b := openStore(t, url), openStore(t, url)
	type ev struct {
		state string
		rev   uint64
	}
	got := make(chan ev, 16)
	stop, err := a.Watch(func(task Task, rev uint64) { got <- ev{task.State, rev} })
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	task, err := b.Add("x", "", "user:u")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Claim(task.ID, "pane:p"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Done(task.ID, "pane:p"); err != nil {
		t.Fatal(err)
	}
	var last uint64
	for _, want := range []string{StateOpen, StateClaimed, StateDone} {
		select {
		case e := <-got:
			if e.state != want || e.rev <= last {
				t.Fatalf("event %+v, want state %s with rev > %d", e, want, last)
			}
			last = e.rev
		case <-time.After(5 * time.Second):
			t.Fatalf("no %s event", want)
		}
	}
}

// channels' review: an offer (a typo'd @name, a pane that closed) must not
// strand a task — the offerer can withdraw it and holds it again; nobody else can.
func TestOffererCanWithdraw(t *testing.T) {
	s := openStore(t, testServer(t))
	task, _ := s.Add("t", "", "user:u")
	if _, err := s.Claim(task.ID, "pane:a"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Offer(task.ID, "pane:a", "user:typo"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Withdraw(task.ID, "pane:b"); err == nil {
		t.Fatal("only the offerer may withdraw")
	}
	got, err := s.Withdraw(task.ID, "pane:a")
	if err != nil || got.State != StateClaimed || got.ClaimedBy != "pane:a" || got.OfferedTo != "" {
		t.Fatalf("withdraw: %+v %v", got, err)
	}
	if _, err := s.Withdraw(task.ID, "pane:a"); err == nil {
		t.Fatal("nothing to withdraw on a claimed task")
	}
}

// Re-claiming your own task reports that nothing changed.
func TestReclaimIsReportedAsAlreadyYours(t *testing.T) {
	s := openStore(t, testServer(t))
	task, _ := s.Add("t", "", "user:u")
	if _, err := s.Claim(task.ID, "user:owner"); err != nil {
		t.Fatal(err)
	}
	_, err := s.Claim(task.ID, "user:owner")
	if !errors.Is(err, ErrAlreadyYours) {
		t.Fatalf("re-claim: %v, want ErrAlreadyYours", err)
	}
}
