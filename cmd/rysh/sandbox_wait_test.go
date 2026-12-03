// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
)

// competitor-boat 11-15 00:03Z: a dev boot takes ~150 s. After create or
// resume the CLI waits on the server's state (poll until running or failed,
// bounded), with a progress line, and a timeout says the sandbox may still
// come up and how to check.

func waitServer(t *testing.T, states ...string) *hosted.Client {
	t.Helper()
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		st := states[len(states)-1]
		if r.Method == http.MethodGet {
			if n < len(states) {
				st = states[n]
			}
			n++
		} else {
			st = states[0]
		}
		mu.Unlock()
		if r.Method == http.MethodPost && !strings.HasSuffix(r.URL.Path, "/resume") {
			w.WriteHeader(http.StatusCreated)
		}
		_, _ = w.Write([]byte(`{"id":"aaaa1111bbbb2222","name":"n","state":"` + st + `","reason":"no room"}`))
	}))
	t.Cleanup(srv.Close)
	return &hosted.Client{Conn: hosted.Conn{URL: srv.URL, APIKey: "fake-wait-key", WorkspaceID: "ws1"}}
}

func fastWait(t *testing.T, max time.Duration) {
	t.Helper()
	oldE, oldM := sandboxPollEvery, sandboxWaitMax
	sandboxPollEvery, sandboxWaitMax = 5*time.Millisecond, max
	t.Cleanup(func() { sandboxPollEvery, sandboxWaitMax = oldE, oldM })
}

func TestCreateWaitsUntilTheSandboxRuns(t *testing.T) {
	fastWait(t, 5*time.Second)
	c := waitServer(t, "booting", "booting", "running")
	var out, errb bytes.Buffer
	code, err := sandboxDo(context.Background(), c, sandboxArgs{Sub: "create", Name: "n"}, nil, &out, &errb)
	if err != nil || code != 0 || !strings.Contains(out.String(), "running") {
		t.Fatalf("code %d err %v out %q errb %q", code, err, out.String(), errb.String())
	}
	if !strings.Contains(errb.String(), "waiting for sandbox aaaa1111bbbb2222") {
		t.Fatalf("no progress line: %q", errb.String())
	}
}

func TestCreateWaitTimeoutSaysItMayStillComeUp(t *testing.T) {
	fastWait(t, 30*time.Millisecond)
	c := waitServer(t, "booting")
	var out, errb bytes.Buffer
	code, _ := sandboxDo(context.Background(), c, sandboxArgs{Sub: "create", Name: "n"}, nil, &out, &errb)
	if code == 0 || !strings.Contains(errb.String(), "may still come up") || !strings.Contains(errb.String(), "rysh sandbox get aaaa1111bbbb2222") {
		t.Fatalf("code %d errb %q", code, errb.String())
	}
}

func TestCreateWaitStopsOnAFailedSandbox(t *testing.T) {
	fastWait(t, 5*time.Second)
	c := waitServer(t, "booting", "failed")
	var out, errb bytes.Buffer
	code, err := sandboxDo(context.Background(), c, sandboxArgs{Sub: "create", Name: "n"}, nil, &out, &errb)
	if code == 0 || err == nil || !strings.Contains(err.Error(), "failed") {
		t.Fatalf("code %d err %v", code, err)
	}
}

func TestResumeWaitsUntilTheSandboxRuns(t *testing.T) {
	fastWait(t, 5*time.Second)
	c := waitServer(t, "resuming", "running")
	var out, errb bytes.Buffer
	code, err := sandboxDo(context.Background(), c, sandboxArgs{Sub: "resume", ID: "aaaa1111bbbb2222"}, nil, &out, &errb)
	if err != nil || code != 0 || !strings.Contains(out.String(), "running") {
		t.Fatalf("code %d err %v out %q errb %q", code, err, out.String(), errb.String())
	}
}
