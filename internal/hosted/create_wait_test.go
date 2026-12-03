// SPDX-License-Identifier: Apache-2.0

package hosted

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// boat-api 11-14 23:20Z: a sandbox create can take up to the server's own
// bound (edge 300 s: boot slot 60 s + guest agent 180 s), but the client gave
// up at 90 s and showed an error for a create the server finished. The create
// waits up to that bound; on a client timeout or a 504 it finds the sandbox
// by its name and says it is still booting.

func createWaitServer(t *testing.T, createStatus int, createDelay time.Duration, listed string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodPost:
			select {
			case <-time.After(createDelay):
			case <-r.Context().Done():
				return
			}
			w.WriteHeader(createStatus)
			if createStatus == http.StatusCreated {
				_, _ = w.Write([]byte(`{"id":"aaaa1111bbbb2222","name":"n","state":"running"}`))
			} else {
				_, _ = w.Write([]byte(`{"error":"gateway timeout"}`))
			}
		case http.MethodGet:
			_, _ = w.Write([]byte(listed))
		}
	}))
	t.Cleanup(srv.Close)
	return drvClient(srv)
}

func withCreateTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	old := sandboxCreateTimeout
	sandboxCreateTimeout = d
	t.Cleanup(func() { sandboxCreateTimeout = old })
}

func TestSandboxCreateWaitsPastTheOldNinetySeconds(t *testing.T) {
	if sandboxCreateTimeout < 300*time.Second {
		t.Fatalf("create waits %v, less than the server's own 300 s bound", sandboxCreateTimeout)
	}
}

func TestSandboxCreateTimeoutFindsTheSandboxByName(t *testing.T) {
	withCreateTimeout(t, 100*time.Millisecond)
	// The first POST times out on the client; the same-key resend gets a 504
	// too, so the name lookup is what finds it.
	c := createWaitServer(t, http.StatusGatewayTimeout, 2*time.Second,
		`{"sandboxes":[{"id":"aaaa1111bbbb2222","name":"n","state":"booting"},{"id":"cccc3333dddd4444","name":"other","state":"running"}]}`)
	sb, err := c.SandboxCreate(context.Background(), SandboxCreateOptions{Name: "n"})
	if !errors.Is(err, ErrStillBooting) || sb.ID != "aaaa1111bbbb2222" || sb.State != "booting" {
		t.Fatalf("sb %+v err %v", sb, err)
	}
}

func TestSandboxCreate504FindsTheSandboxByName(t *testing.T) {
	c := createWaitServer(t, http.StatusGatewayTimeout, 0,
		`{"sandboxes":[{"id":"aaaa1111bbbb2222","name":"n","state":"booting"}]}`)
	sb, err := c.SandboxCreate(context.Background(), SandboxCreateOptions{Name: "n"})
	if !errors.Is(err, ErrStillBooting) || sb.ID != "aaaa1111bbbb2222" {
		t.Fatalf("sb %+v err %v", sb, err)
	}
}

// Unnamed, and the same-key resend fails too: nothing to find it by, so the
// error stays an error.
func TestSandboxCreateTimeoutWithoutANameStaysAnError(t *testing.T) {
	c := createWaitServer(t, http.StatusGatewayTimeout, 0, `{"sandboxes":[]}`)
	if _, err := c.SandboxCreate(context.Background(), SandboxCreateOptions{}); err == nil || errors.Is(err, ErrStillBooting) {
		t.Fatalf("err %v", err)
	}
}

// boat-api 23:23Z: an UNNAMED create the server still finishes must not leave
// a sandbox the user never sees. On a timeout or 504 the client re-sends the
// same POST with the same Idempotency-Key, and the server answers the
// sandbox it already made for that key: one sandbox, "still booting".
func TestSandboxCreateResendsTheSameKeyAfterA504(t *testing.T) {
	var mu sync.Mutex
	var keys []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			_, _ = w.Write([]byte(`{"sandboxes":[]}`))
			return
		}
		mu.Lock()
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		n := len(keys)
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(http.StatusGatewayTimeout)
			_, _ = w.Write([]byte(`{"error":"gateway timeout"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"eeee5555ffff6666","name":"","state":"booting"}`))
	}))
	t.Cleanup(srv.Close)
	c := drvClient(srv)
	sb, err := c.SandboxCreate(context.Background(), SandboxCreateOptions{})
	if !errors.Is(err, ErrStillBooting) || sb.ID != "eeee5555ffff6666" {
		t.Fatalf("sb %+v err %v", sb, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] {
		t.Fatalf("the retry must re-send the same Idempotency-Key exactly once: %q", keys)
	}
}
