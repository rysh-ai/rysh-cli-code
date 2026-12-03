// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
)

// competitor-boat 11-15 08:11Z: the server ends an events stream every 5 min
// with "reconnect". rysh sandbox events reopens it (a short pause, like
// hosted/runci.go) until ctx ends or an "end" event; "reconnect" itself is
// not printed.
func TestSandboxEventsReopensAfterReconnect(t *testing.T) {
	old := sandboxEventsPause
	sandboxEventsPause = 5 * time.Millisecond
	t.Cleanup(func() { sandboxEventsPause = old })
	var mu sync.Mutex
	streams := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		streams++
		n := streams
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: panes\ndata: {\"n\":%d}\n\n", n)
		if n < 3 {
			fmt.Fprint(w, "event: reconnect\ndata: {}\n\n")
			return
		}
		fmt.Fprint(w, "event: end\ndata: {}\n\n")
	}))
	t.Cleanup(srv.Close)
	c := &hosted.Client{Conn: hosted.Conn{URL: srv.URL, APIKey: "fake-events-key", WorkspaceID: "ws1"}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var out, errb bytes.Buffer
	code, err := sandboxDo(ctx, c, sandboxArgs{Sub: "events", ID: "abc12345"}, nil, &out, &errb)
	if err != nil || code != 0 {
		t.Fatalf("code %d err %v errb %q", code, err, errb.String())
	}
	mu.Lock()
	n := streams
	mu.Unlock()
	if n != 3 {
		t.Fatalf("streams opened %d, want 3 (two reconnects, then end)", n)
	}
	if strings.Count(out.String(), "panes ") != 3 || strings.Contains(out.String(), "reconnect") {
		t.Fatalf("out %q", out.String())
	}
}
