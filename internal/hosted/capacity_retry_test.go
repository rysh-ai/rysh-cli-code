// SPDX-License-Identifier: Apache-2.0

package hosted

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// BG go-live S4 (0.2.20 pre-work, competitor-boat): when no sandbox host has room rysh-server
// answers 503 + Retry-After (rysh-server hostedRunnerError) and nothing was started. The client
// waits as the server asks (each wait capped), tries again a bounded number of times, then shows
// the server's limited-preview sentence. Only a 503 that carries Retry-After is retried.

const capacityMsg = "rysh Sandboxes is in limited preview and has no room right now. Try again in a few minutes."

type capServer struct {
	mu     sync.Mutex
	bodies []string
	// answer returns status and Retry-After ("" = none) for the n-th request (0-based).
	answer func(n int) (int, string)
}

func (s *capServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	n := len(s.bodies)
	s.bodies = append(s.bodies, r.Method+" "+string(bytes.TrimSpace(b)))
	s.mu.Unlock()
	status, ra := s.answer(n)
	if ra != "" {
		w.Header().Set("Retry-After", ra)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	switch {
	case status == http.StatusServiceUnavailable:
		_, _ = io.WriteString(w, `{"error":"`+capacityMsg+`"}`)
	case status >= 400:
		_, _ = io.WriteString(w, `{"error":"no"}`)
	case status != http.StatusNoContent:
		_, _ = io.WriteString(w, `{"id":"423b54f6fd36fa94","name":"n","state":"running","size":"default"}`)
	}
}

func (s *capServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.bodies)
}

type waits struct {
	mu   sync.Mutex
	got  []time.Duration
	note []string
}

func capClient(t *testing.T, s *capServer, w *waits) *Client {
	t.Helper()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	c := drvClient(srv)
	c.Retry.Sleep = func(ctx context.Context, d time.Duration) error {
		w.mu.Lock()
		w.got = append(w.got, d)
		w.mu.Unlock()
		return ctx.Err()
	}
	c.Retry.Notify = func(attempt, max int, wait time.Duration) {
		w.mu.Lock()
		w.note = append(w.note, fmt.Sprintf("%d/%d %v", attempt, max, wait))
		w.mu.Unlock()
	}
	return c
}

func TestCapacity503IsRetriedAfterRetryAfter(t *testing.T) {
	s := &capServer{answer: func(n int) (int, string) {
		if n < 2 {
			return http.StatusServiceUnavailable, "7"
		}
		return http.StatusCreated, ""
	}}
	w := &waits{}
	c := capClient(t, s, w)
	sb, err := c.SandboxCreate(context.Background(), SandboxCreateOptions{Name: "n", Size: "default"})
	if err != nil || sb.ID != "423b54f6fd36fa94" {
		t.Fatalf("create = %+v %v", sb, err)
	}
	if s.count() != 3 {
		t.Fatalf("requests = %d, want 3", s.count())
	}
	if s.bodies[0] != s.bodies[1] || s.bodies[1] != s.bodies[2] {
		t.Fatalf("each try must send the same body: %q", s.bodies)
	}
	if len(w.got) != 2 || w.got[0] != 7*time.Second || w.got[1] != 7*time.Second {
		t.Fatalf("waits = %v, want [7s 7s]", w.got)
	}
	if len(w.note) != 2 || w.note[0] != "1/3 7s" || w.note[1] != "2/3 7s" {
		t.Fatalf("notices = %v, want [1/3 7s 2/3 7s]", w.note)
	}
}

func TestCapacity503GivesUpAfterTheBoundWithTheServerSentence(t *testing.T) {
	s := &capServer{answer: func(int) (int, string) { return http.StatusServiceUnavailable, "600" }}
	w := &waits{}
	c := capClient(t, s, w)
	_, err := c.SandboxCreate(context.Background(), SandboxCreateOptions{Name: "n"})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusServiceUnavailable || ae.Msg != capacityMsg {
		t.Fatalf("err = %v, want the 503 limited-preview sentence", err)
	}
	if s.count() != 4 || len(w.got) != 3 {
		t.Fatalf("requests %d waits %v, want 1 + 3 retries", s.count(), w.got)
	}
	for _, d := range w.got {
		if d != 60*time.Second {
			t.Fatalf("waits = %v, want each capped at 60s", w.got)
		}
	}
}

func TestCapacityRetryBoundIsSettable(t *testing.T) {
	s := &capServer{answer: func(int) (int, string) { return http.StatusServiceUnavailable, "5" }}
	w := &waits{}
	c := capClient(t, s, w)
	c.Retry.Max, c.Retry.MaxWait = 1, 2*time.Second
	_, _ = c.SandboxCreate(context.Background(), SandboxCreateOptions{Name: "n"})
	if s.count() != 2 || len(w.got) != 1 || w.got[0] != 2*time.Second {
		t.Fatalf("requests %d waits %v, want 2 and [2s]", s.count(), w.got)
	}
	s2 := &capServer{answer: func(int) (int, string) { return http.StatusServiceUnavailable, "5" }}
	c2 := capClient(t, s2, &waits{})
	c2.Retry.Max = -1
	_, _ = c2.SandboxCreate(context.Background(), SandboxCreateOptions{Name: "n"})
	if s2.count() != 1 {
		t.Fatalf("Max -1: requests %d, want 1", s2.count())
	}
}

func TestCapacityRetryAfterZeroWaitsAtLeastASecond(t *testing.T) {
	s := &capServer{answer: func(n int) (int, string) {
		if n == 0 {
			return http.StatusServiceUnavailable, "0"
		}
		return http.StatusCreated, ""
	}}
	w := &waits{}
	c := capClient(t, s, w)
	if _, err := c.SandboxCreate(context.Background(), SandboxCreateOptions{Name: "n"}); err != nil {
		t.Fatal(err)
	}
	if len(w.got) != 1 || w.got[0] != time.Second {
		t.Fatalf("waits = %v, want [1s]", w.got)
	}
}

func TestOnlyA503WithRetryAfterIsRetried(t *testing.T) {
	for name, ans := range map[string]struct {
		status int
		ra     string
	}{
		"503 without Retry-After": {http.StatusServiceUnavailable, ""},
		"503 with an HTTP date":   {http.StatusServiceUnavailable, "Wed, 21 Oct 2026 07:28:00 GMT"},
		"503 negative":            {http.StatusServiceUnavailable, "-5"},
		"429 with Retry-After":    {http.StatusTooManyRequests, "3"},
		"502 with Retry-After":    {http.StatusBadGateway, "3"},
	} {
		t.Run(name, func(t *testing.T) {
			s := &capServer{answer: func(int) (int, string) { return ans.status, ans.ra }}
			w := &waits{}
			c := capClient(t, s, w)
			if _, err := c.SandboxCreate(context.Background(), SandboxCreateOptions{Name: "n"}); err == nil {
				t.Fatal("want an error")
			}
			if s.count() != 1 || len(w.got) != 0 {
				t.Fatalf("requests %d waits %v, want 1 and none", s.count(), w.got)
			}
		})
	}
}

func TestCapacityWaitEndsWithTheContext(t *testing.T) {
	s := &capServer{answer: func(int) (int, string) { return http.StatusServiceUnavailable, "30" }}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	c := drvClient(srv) // the real timer
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.SandboxCreate(ctx, SandboxCreateOptions{Name: "n"})
	if err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("err %v after %v, want a prompt context error", err, time.Since(start))
	}
	if s.count() != 1 {
		t.Fatalf("requests = %d, want 1", s.count())
	}
}

func TestCapacity503IsRetriedForFileUploads(t *testing.T) {
	s := &capServer{answer: func(n int) (int, string) {
		if n == 0 {
			return http.StatusServiceUnavailable, "2"
		}
		return http.StatusNoContent, ""
	}}
	c := capClient(t, s, &waits{})
	if err := c.SandboxPutFile(context.Background(), "423b54f6fd36fa94", "/tmp/a", []byte("data")); err != nil {
		t.Fatal(err)
	}
	if s.count() != 2 || s.bodies[0] != s.bodies[1] || s.bodies[1] != "PUT data" {
		t.Fatalf("bodies = %q, want the same upload twice", s.bodies)
	}
}
