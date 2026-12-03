// SPDX-License-Identifier: Apache-2.0

package hosted

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// P3b (boat-api 23:44Z, competitor-boat's rule): a backend recreated
// mid-request drops the connection (EOF). An idempotent call (GET, DELETE)
// retries once; exec, prompt and steer never retry (a retried exec can run a
// command twice) and say plainly that the command may or may not have run.

// dropFirst closes the connection without an answer on the first n requests.
type dropFirst struct {
	mu    sync.Mutex
	n     int
	calls []string
	body  string
}

func (d *dropFirst) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	d.calls = append(d.calls, r.Method+" "+r.URL.Path)
	drop := len(d.calls) <= d.n
	d.mu.Unlock()
	if drop {
		hj, ok := w.(http.Hijacker)
		if !ok {
			panic("no hijacker")
		}
		conn, _, _ := hj.Hijack()
		_ = conn.Close()
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(d.body))
}

func (d *dropFirst) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.calls)
}

func dropClient(t *testing.T, d *dropFirst) *Client {
	t.Helper()
	srv := httptest.NewServer(d)
	t.Cleanup(srv.Close)
	return drvClient(srv)
}

func TestAnIdempotentCallRetriesOnceAfterADroppedConnection(t *testing.T) {
	d := &dropFirst{n: 1, body: `{"sandboxes":[{"id":"aaaa1111bbbb2222","name":"n","state":"running"}]}`}
	c := dropClient(t, d)
	l, err := c.SandboxList(context.Background())
	if err != nil || len(l) != 1 || d.count() != 2 {
		t.Fatalf("list %+v err %v calls %d", l, err, d.count())
	}
	// Twice in a row: one retry only, then the error.
	d2 := &dropFirst{n: 2, body: `{"sandboxes":[]}`}
	if _, err := dropClient(t, d2).SandboxList(context.Background()); err == nil || d2.count() != 2 {
		t.Fatalf("err %v calls %d", err, d2.count())
	}
}

func TestExecIsNeverRetriedAfterADroppedConnection(t *testing.T) {
	d := &dropFirst{n: 1, body: `{"exit_code":0}`}
	c := dropClient(t, d)
	_, err := c.SandboxExec(context.Background(), "aaaa1111bbbb2222", SandboxExecRequest{Argv: []string{"true"}})
	if err == nil || d.count() != 1 {
		t.Fatalf("exec err %v calls %d: an exec must not be sent twice", err, d.count())
	}
	if !strings.Contains(err.Error(), "may or may not have run") {
		t.Fatalf("exec error does not say the command may have run: %v", err)
	}
	ds := &dropFirst{n: 1, body: `{}`}
	if err := dropClient(t, ds).SandboxSteer(context.Background(), "aaaa1111bbbb2222", drvPane, "go on"); err == nil || ds.count() != 1 || !strings.Contains(err.Error(), "may or may not") {
		t.Fatalf("steer err %v calls %d: a steer must not be sent twice", err, ds.count())
	}
}

// A create dropped mid-request takes the same-key resend (it carries an
// Idempotency-Key, so the server answers the run it already made).
func TestADroppedCreateResendsTheSameKey(t *testing.T) {
	d := &dropFirst{n: 1, body: `{"id":"eeee5555ffff6666","name":"","state":"booting"}`}
	c := dropClient(t, d)
	sb, err := c.SandboxCreate(context.Background(), SandboxCreateOptions{})
	if !errors.Is(err, ErrStillBooting) || sb.ID != "eeee5555ffff6666" || d.count() != 2 {
		t.Fatalf("sb %+v err %v calls %d", sb, err, d.count())
	}
}
