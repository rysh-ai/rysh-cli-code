// SPDX-License-Identifier: Apache-2.0

package teamapprove

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// The contract's "Daemon side, done means" list, against a fake server that
// answers like server-core's T1b routes (rysh-server 85356e96).

type fakeAPI struct {
	mu        sync.Mutex
	posts     []Request
	selfPosts []Request
	closes    []string // "<id>:<reason>"
	postErr   error
	selfErr   error
	closeErr  error
	shares    []Request
	shareErr  error
}

func (f *fakeAPI) PostShare(_ context.Context, r Request) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.shares = append(f.shares, r)
	return f.shareErr
}

func (f *fakeAPI) PostSelf(_ context.Context, r Request) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.selfPosts = append(f.selfPosts, r)
	return f.selfErr
}

func (f *fakeAPI) Post(_ context.Context, r Request) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posts = append(f.posts, r)
	return f.postErr
}

func (f *fakeAPI) Close(_ context.Context, id, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closes = append(f.closes, id+":"+reason)
	return f.closeErr
}

type harness struct {
	api     *fakeAPI
	b       *Bridge
	now     time.Time
	policy  Policy
	answers []string // "<pane>:<request>:<decision>"
	logs    []string
}

func newHarness(t *testing.T) *harness {
	h := &harness{api: &fakeAPI{}, now: time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC),
		policy: Policy{Trusted: true, Team: true, Share: ShareControl}}
	h.b = &Bridge{
		API:      h.api,
		DaemonID: "0123456789abcdef0123456789abcdef",
		Policy:   func(string) Policy { return h.policy },
		PaneName: func(id string) string { return "dev-" + id },
		Redact:   func(s string) string { return strings.ReplaceAll(s, "sk-fake-t1b", "<redacted>") },
		Respond: func(pane string, r msg.MsgApprovalResponse) {
			h.answers = append(h.answers, pane+":"+r.RequestID+":"+string(r.Decision))
		},
		Log: func(m string, kv ...any) { h.logs = append(h.logs, m+" "+fmt.Sprint(kv...)) },
		Now: func() time.Time { return h.now },
	}
	return h
}

func destructive(id, desc string) msg.MsgApprovalRequest {
	return msg.MsgApprovalRequest{RequestID: id, Type: msg.ApprovalTypeDestructive, Description: desc}
}

func remote(t *testing.T, id, decision string) []byte {
	b, err := json.Marshal(Answer{RequestID: id, Decision: decision, ApproverID: "user-77"})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// 1: one POST with exactly the contract fields; summary redacted; expiry is
// the gate's own timeout.
func TestBridgeSendsOnePostForASharedPane(t *testing.T) {
	h := newHarness(t)
	h.b.Request(context.Background(), "p1", destructive("r1", "Execute potentially destructive command: rm sk-fake-t1b"))
	if len(h.api.posts) != 1 {
		t.Fatalf("posts = %d, want 1", len(h.api.posts))
	}
	p := h.api.posts[0]
	if p.RequestID != "r1" || p.DaemonID != h.b.DaemonID || p.PaneID != "p1" || p.PaneName != "dev-p1" || p.Kind != "tool" {
		t.Fatalf("post %+v", p)
	}
	if strings.Contains(p.Summary, "sk-fake-t1b") {
		t.Fatalf("summary not redacted: %q", p.Summary)
	}
	if !p.ExpiresAt.Equal(h.now.Add(GateTimeout)) {
		t.Fatalf("expires_at %v, want now + %v", p.ExpiresAt, GateTimeout)
	}
	// The same request seen twice (a re-delivery) is still one POST (T1-3).
	h.b.Request(context.Background(), "p1", destructive("r1", "again"))
	if len(h.api.posts) != 1 {
		t.Fatalf("a re-delivered request was POSTed again")
	}
}

// 2: no request at all unless trusted, Team, and shared in control mode or
// opted in; ask_user's questions never; no minted daemon id never.
func TestBridgeSendsNothingOutsideThePolicy(t *testing.T) {
	for name, set := range map[string]func(h *harness){
		"untrusted":                       func(h *harness) { h.policy.Trusted = false },
		"not Team":                        func(h *harness) { h.policy.Team = false },
		"view-only share":                 func(h *harness) { h.policy.Share = ShareView },
		"unshared":                        func(h *harness) { h.policy.Share = ShareNone },
		"no minted id":                    func(h *harness) { h.b.DaemonID = "" },
		"a session name, not a minted id": func(h *harness) { h.b.DaemonID = "my-session" },
	} {
		h := newHarness(t)
		set(h)
		h.b.Request(context.Background(), "p1", destructive("r1", "rm"))
		if len(h.api.posts) != 0 {
			t.Errorf("%s: %d post(s)", name, len(h.api.posts))
		}
	}
	h := newHarness(t)
	h.b.Request(context.Background(), "p1", msg.MsgApprovalRequest{RequestID: "q", Type: msg.ApprovalTypeQuestion, Description: "which?"})
	if len(h.api.posts) != 0 {
		t.Error("an ask_user question went upstream")
	}
}

// 3 + T1-4: a remote approve releases the local gate as a plain yes and the
// log names the approver id; deny refuses; unknown, second and malformed
// answers are ignored.
func TestBridgeRemoteAnswersReachTheLocalGate(t *testing.T) {
	h := newHarness(t)
	h.b.Request(context.Background(), "p1", destructive("r1", "rm"))
	h.b.Request(context.Background(), "p2", destructive("r2", "rm"))
	h.b.Remote(remote(t, "r1", "approve"))
	h.b.Remote(remote(t, "r1", "deny"))
	h.b.Remote(remote(t, "r2", "deny"))
	h.b.Remote(remote(t, "nope", "approve"))
	h.b.Remote([]byte("{not json"))
	want := []string{"p1:r1:" + string(msg.DecisionYes), "p2:r2:" + string(msg.DecisionNo)}
	if fmt.Sprint(h.answers) != fmt.Sprint(want) {
		t.Fatalf("answers %v, want %v", h.answers, want)
	}
	if !strings.Contains(strings.Join(h.logs, "\n"), "user-77") {
		t.Fatalf("the decision log does not name the approver id:\n%s", strings.Join(h.logs, "\n"))
	}
	// An answered request is closed on the server by the answer itself: no
	// close POST from the daemon.
	if len(h.api.closes) != 0 {
		t.Fatalf("closes after remote answers: %v", h.api.closes)
	}
}

// 4: a local answer first: close is POSTed and a later remote answer ignored.
func TestBridgeLocalAnswerClosesUpstream(t *testing.T) {
	h := newHarness(t)
	h.b.Request(context.Background(), "p1", destructive("r1", "rm"))
	h.b.Local(context.Background(), msg.MsgApprovalResponse{RequestID: "r1", Decision: msg.DecisionYes})
	h.b.Remote(remote(t, "r1", "deny"))
	if len(h.answers) != 0 {
		t.Fatalf("a remote answer after a local one reached the gate: %v", h.answers)
	}
	if fmt.Sprint(h.api.closes) != "[r1:answered]" {
		t.Fatalf("closes %v", h.api.closes)
	}
	// The bridge's own remote answer echoes back on the response subject; it
	// must not POST close for a request the server already closed.
	h.b.Request(context.Background(), "p1", destructive("r2", "rm"))
	h.b.Remote(remote(t, "r2", "approve"))
	h.b.Local(context.Background(), msg.MsgApprovalResponse{RequestID: "r2", Decision: msg.DecisionYes})
	if len(h.api.closes) != 1 {
		t.Fatalf("the echo of a remote answer POSTed close: %v", h.api.closes)
	}
}

// 5: timeout: the gate denies by itself; the daemon POSTs close "expired".
func TestBridgeSweepClosesExpired(t *testing.T) {
	h := newHarness(t)
	h.b.Request(context.Background(), "p1", destructive("r1", "rm"))
	h.now = h.now.Add(GateTimeout + time.Second)
	h.b.Sweep(context.Background())
	if fmt.Sprint(h.api.closes) != "[r1:expired]" {
		t.Fatalf("closes %v", h.api.closes)
	}
	h.b.Remote(remote(t, "r1", "approve"))
	if len(h.answers) != 0 {
		t.Fatalf("an answer after expiry reached the gate: %v", h.answers)
	}
}

// 7 + T1-3: server down: the local gate is untouched, one log line, no
// retry; the 21st open request stays local, logged once; a 403 stops sending
// for this daemon; a 409 on close is "already closed", not an error.
func TestBridgeBestEffort(t *testing.T) {
	h := newHarness(t)
	h.api.postErr = errors.New("team approvals: could not reach the server")
	h.b.Request(context.Background(), "p1", destructive("r1", "rm"))
	h.b.Request(context.Background(), "p1", destructive("r2", "rm"))
	if len(h.api.posts) != 2 || len(h.answers) != 0 {
		t.Fatalf("posts %d answers %v", len(h.api.posts), h.answers)
	}
	if n := countLogs(h.logs, "could not"); n != 1 {
		t.Fatalf("server-down logged %d times, want once:\n%s", n, strings.Join(h.logs, "\n"))
	}
	h.b.Local(context.Background(), msg.MsgApprovalResponse{RequestID: "r1", Decision: msg.DecisionNo})
	if len(h.api.closes) != 0 {
		t.Fatalf("closed a request that never reached the server: %v", h.api.closes)
	}

	h = newHarness(t)
	for i := 0; i < MaxOpen+2; i++ {
		h.b.Request(context.Background(), "p1", destructive(fmt.Sprintf("r%d", i), "rm"))
	}
	if len(h.api.posts) != MaxOpen {
		t.Fatalf("posts %d, want %d", len(h.api.posts), MaxOpen)
	}
	if n := countLogs(h.logs, "stay local"); n != 1 {
		t.Fatalf("over-cap logged %d times, want once", n)
	}

	h = newHarness(t)
	h.api.postErr = &StatusError{Code: 403}
	h.b.Request(context.Background(), "p1", destructive("r1", "rm"))
	h.b.Request(context.Background(), "p1", destructive("r2", "rm"))
	if len(h.api.posts) != 1 {
		t.Fatalf("a 403 did not stop sending: %d posts", len(h.api.posts))
	}

	h = newHarness(t)
	h.api.closeErr = &StatusError{Code: 409}
	h.b.Request(context.Background(), "p1", destructive("r1", "rm"))
	h.b.Local(context.Background(), msg.MsgApprovalResponse{RequestID: "r1", Decision: msg.DecisionYes})
	if n := countLogs(h.logs, "409"); n != 0 {
		t.Fatalf("a 409 on close was logged as an error")
	}
}

// 6: the daemon subscribes to its own literal answer subject and never to a
// wildcard.
func TestAnswerSubject(t *testing.T) {
	got, ok := AnswerSubject("ws1", "0123456789abcdef0123456789abcdef")
	if !ok || got != "ws.ws1.approvals.answer.0123456789abcdef0123456789abcdef" {
		t.Fatalf("%q %v", got, ok)
	}
	for _, bad := range [][2]string{{"ws1", "*"}, {"ws1", ">"}, {"*", "0123456789abcdef0123456789abcdef"}, {"ws.1", "0123456789abcdef0123456789abcdef"}, {"ws1", "my-session"}, {"", "0123456789abcdef0123456789abcdef"}} {
		if s, ok := AnswerSubject(bad[0], bad[1]); ok {
			t.Errorf("AnswerSubject(%q, %q) = %q, want refused", bad[0], bad[1], s)
		}
	}
}

func TestClientStatusErrors(t *testing.T) {
	var se *StatusError
	if !errors.As(fmt.Errorf("x: %w", &StatusError{Code: 429}), &se) || se.Code != 429 {
		t.Fatal("StatusError does not unwrap")
	}
}

func countLogs(logs []string, sub string) int {
	n := 0
	for _, l := range logs {
		if strings.Contains(l, sub) {
			n++
		}
	}
	return n
}

// A server without the T1b routes (an older self-host, prod before S2)
// answers 404: like a 403, stop sending, stay local, log once.
func TestBridgeStopsOnAServerWithoutTheRoutes(t *testing.T) {
	h := newHarness(t)
	h.api.postErr = &StatusError{Code: 404}
	for i := 0; i < 3; i++ {
		h.b.Request(context.Background(), "p1", destructive(fmt.Sprintf("r%d", i), "rm"))
	}
	if len(h.api.posts) != 1 {
		t.Fatalf("a 404 did not stop sending: %d posts", len(h.api.posts))
	}
	if len(h.logs) != 1 {
		t.Fatalf("logged %d times, want once:\n%s", len(h.logs), strings.Join(h.logs, "\n"))
	}
}

// PWA: the bridge tells which request a pane waits on upstream (for the S3
// notify's approval_id); none once it is answered locally.
func TestBridgeOpenFor(t *testing.T) {
	h := newHarness(t)
	if h.b.OpenFor("p1") != "" {
		t.Fatal("no request yet")
	}
	h.b.Request(context.Background(), "p1", destructive("r1", "rm build"))
	if got := h.b.OpenFor("p1"); got != "r1" {
		t.Fatalf("open %q", got)
	}
	if got := h.b.OpenFor("p2"); got != "" {
		t.Fatalf("another pane %q", got)
	}
	h.b.Local(context.Background(), msg.MsgApprovalResponse{RequestID: "r1", Decision: msg.DecisionYes})
	if got := h.b.OpenFor("p1"); got != "" {
		t.Fatalf("after the local answer %q", got)
	}
}
