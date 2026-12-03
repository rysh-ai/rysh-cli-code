// SPDX-License-Identifier: Apache-2.0

package remote

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// queryBackend is a fakeBackend that also answers queries (row TL: a Boat
// pane's timeline is read by the sandbox's own daemon).
type queryBackend struct {
	*fakeBackend
	mu    sync.Mutex
	asked []string
	block chan struct{}
}

func (b *queryBackend) Query(kind, pane string, params json.RawMessage) (json.RawMessage, error) {
	b.mu.Lock()
	b.asked = append(b.asked, kind+" "+pane+" "+string(params))
	block := b.block
	b.mu.Unlock()
	if block != nil {
		<-block
	}
	if pane == "p-err" {
		return nil, errors.New("no transcript")
	}
	return json.RawMessage(`{"source":"claude","events":[{"id":"e1","kind":"prompt"}],"next_since":3}`), nil
}

func TestQueryAnsweredWhenTheServerOffersIt(t *testing.T) {
	b := &queryBackend{fakeBackend: newFakeBackend(oneTab("t1", "p1", "p-err"))}
	c, _ := startPairWith(t, b)
	h, err := c.Handshake(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Caps) != 1 || h.Caps[0] != CapTimeline || !c.Can(CapTimeline) {
		t.Fatalf("hello caps = %v", h.Caps)
	}
	nextFrame(t, c, FrameLayout) // the server knows p1 before it is asked
	res, err := c.Query(context.Background(), CapTimeline, "p1", json.RawMessage(`{"since":2,"limit":5}`))
	if err != nil || !strings.Contains(string(res), `"next_since":3`) {
		t.Fatalf("query = %s, %v", res, err)
	}
	b.mu.Lock()
	asked := strings.Join(b.asked, "|")
	b.mu.Unlock()
	if asked != `timeline p1 {"since":2,"limit":5}` {
		t.Errorf("backend asked %q", asked)
	}
	if _, err := c.Query(context.Background(), CapTimeline, "p-err", nil); err == nil || !strings.Contains(err.Error(), "no transcript") {
		t.Errorf("a backend error must come back as the error: %v", err)
	}
	// Fail closed, as for commands: only panes of the current layout, only
	// known kinds.
	if _, err := c.Query(context.Background(), CapTimeline, "not-a-pane", nil); err == nil || !strings.Contains(err.Error(), "not in the remote session") {
		t.Errorf("a pane outside the layout: %v", err)
	}
	if _, err := c.Query(context.Background(), "files", "p1", nil); !errors.Is(err, ErrUnsupported) {
		t.Errorf("a kind the server did not offer is refused here, unsent: %v", err)
	}
}

// An older remote (a backend without Query) offers nothing, and the client
// never sends it a frame it would answer with an error.
func TestQueryNotSentToAnOlderRemote(t *testing.T) {
	b := newFakeBackend(oneTab("t1", "p1"))
	c, _ := startPair(t, b, ServeOptions{}, ClientOptions{})
	h, err := c.Handshake(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Caps) != 0 || c.Can(CapTimeline) {
		t.Fatalf("an older backend offered %v", h.Caps)
	}
	if _, err := c.Query(context.Background(), CapTimeline, "p1", nil); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("query to an older remote: %v", err)
	}
	if err := c.Ping(context.Background()); err != nil {
		t.Fatalf("the connection must stay up: %v", err)
	}
}

// A slow query does not hold up the stream: pings and commands still answer,
// and more than maxQueriesInFlight at once are refused busy.
func TestQueryRunsBesideTheStream(t *testing.T) {
	b := &queryBackend{fakeBackend: newFakeBackend(oneTab("t1", "p1")), block: make(chan struct{})}
	c, _ := startPairWith(t, b)
	if _, err := c.Handshake(context.Background()); err != nil {
		t.Fatal(err)
	}
	nextFrame(t, c, FrameLayout)
	errs := make(chan error, maxQueriesInFlight+1)
	for i := 0; i < maxQueriesInFlight; i++ {
		go func() {
			_, err := c.Query(context.Background(), CapTimeline, "p1", nil)
			errs <- err
		}()
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		b.mu.Lock()
		n := len(b.asked)
		b.mu.Unlock()
		if n == maxQueriesInFlight {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d queries reached the backend", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := c.Ping(context.Background()); err != nil {
		t.Fatalf("a ping waited behind a slow query: %v", err)
	}
	if _, err := c.Query(context.Background(), CapTimeline, "p1", nil); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Errorf("a query over the in-flight cap: %v", err)
	}
	close(b.block)
	for i := 0; i < maxQueriesInFlight; i++ {
		if err := <-errs; err != nil {
			t.Errorf("blocked query: %v", err)
		}
	}
}

func startPairWith(t *testing.T, b *queryBackend) (*Client, chan error) {
	t.Helper()
	cEnd, sr, sw := pipePair()
	served := make(chan error, 1)
	go func() {
		err := Serve(context.Background(), sr, sw, b, ServeOptions{})
		_ = sw.Close()
		_ = sr.Close()
		served <- err
	}()
	c := NewClient(cEnd, ClientOptions{})
	t.Cleanup(func() { _ = c.Close() })
	return c, served
}
