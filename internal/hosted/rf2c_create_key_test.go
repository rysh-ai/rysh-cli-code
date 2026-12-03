// SPDX-License-Identifier: Apache-2.0

package hosted

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// RF-2C (competitor-boat 11-27): every create carries one Idempotency-Key
// (the server takes up to 128 chars and answers the first run for a key it
// has seen), and the RF-2b resend after a dropped answer reuses it, so a
// retried create never makes a second sandbox.

// keyedCreates makes one sandbox per new Idempotency-Key, as the server does
// (a request with no key always makes a new one), and drops the connection
// on the first `drops` requests after making the sandbox.
type keyedCreates struct {
	mu    sync.Mutex
	keys  []string
	made  map[string]bool
	drops int
}

func (k *keyedCreates) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	k.mu.Lock()
	key := r.Header.Get("Idempotency-Key")
	k.keys = append(k.keys, key)
	if k.made == nil {
		k.made = map[string]bool{}
	}
	if key == "" {
		key = fmt.Sprintf("no-key-%d", len(k.keys))
	}
	k.made[key] = true
	drop := k.drops > 0
	if drop {
		k.drops--
	}
	k.mu.Unlock()
	if drop {
		conn, _, _ := w.(http.Hijacker).Hijack()
		_ = conn.Close()
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"id":"eeee5555ffff6666","name":"","state":"booting"}`))
}

func TestRF2CADroppedCreateIsResentWithItsOwnKeyAndMakesOneSandbox(t *testing.T) {
	k := &keyedCreates{drops: 1}
	srv := httptest.NewServer(k)
	t.Cleanup(srv.Close)
	sb, err := drvClient(srv).SandboxCreate(context.Background(), SandboxCreateOptions{})
	if !errors.Is(err, ErrStillBooting) || sb.ID != "eeee5555ffff6666" {
		t.Fatalf("sb %+v err %v", sb, err)
	}
	if len(k.keys) != 2 || k.keys[0] == "" || k.keys[0] != k.keys[1] || len(k.keys[0]) > 128 {
		t.Fatalf("keys sent %q: want one non-empty key of at most 128 chars, sent twice", k.keys)
	}
	if len(k.made) != 1 {
		t.Fatalf("the server made %d sandboxes for one create, want 1", len(k.made))
	}
}

func TestRF2CTwoCreatesSendTwoKeys(t *testing.T) {
	k := &keyedCreates{}
	srv := httptest.NewServer(k)
	t.Cleanup(srv.Close)
	c := drvClient(srv)
	for i := 0; i < 2; i++ {
		if _, err := c.SandboxCreate(context.Background(), SandboxCreateOptions{}); err != nil && !errors.Is(err, ErrStillBooting) {
			t.Fatal(err)
		}
	}
	if len(k.keys) != 2 || k.keys[0] == "" || k.keys[0] == k.keys[1] {
		t.Fatalf("keys %q: two creates must send two different keys", k.keys)
	}
}
