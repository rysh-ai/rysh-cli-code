// SPDX-License-Identifier: Apache-2.0

package web

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/taskboard"
)

func TestTaskChangedFrame(t *testing.T) {
	b, err := taskChangedFrame(taskboard.Task{ID: "t-0123456789ab", State: "claimed", ClaimedBy: "pane:p"}, 7)
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Type string `json:"type"`
		Data struct {
			Task taskboard.Task `json:"task"`
			Rev  uint64         `json:"rev"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &f); err != nil || f.Type != "task_changed" || f.Data.Rev != 7 || f.Data.Task.ClaimedBy != "pane:p" {
		t.Fatalf("%s %v", b, err)
	}
}

func taskStoreForTest(t *testing.T) *taskboard.Store {
	t.Helper()
	srv, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true, JetStream: true, StoreDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(10 * time.Second) {
		t.Fatal("nats not ready")
	}
	t.Cleanup(srv.Shutdown)
	nc, err := nats.Connect(srv.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, _ := nc.JetStream()
	st, err := taskboard.Open(js, "web")
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// web's task_command: request/reply with the store's own error strings.
func TestRunTaskCommand(t *testing.T) {
	st := taskStoreForTest(t)
	r := runTaskCommand(st, windowActor, taskParams{RequestID: "r1", Verb: "add", Title: "ship it"})
	if r.Error != "" || r.Task == nil || r.RequestID != "r1" {
		t.Fatalf("add: %+v", r)
	}
	id := r.Task.ID
	if _, err := st.Claim(id, "pane:p1"); err != nil {
		t.Fatal(err)
	}
	if r := runTaskCommand(st, windowActor, taskParams{Verb: "claim", ID: id}); r.Error != "already claimed by pane:p1" {
		t.Fatalf("claim by the window: %+v", r)
	}
	if r := runTaskCommand(st, windowActor, taskParams{Verb: "list", Filter: "mine"}); r.Error != "" || len(r.Tasks) != 0 {
		t.Fatalf("mine: %+v", r)
	}
	if _, err := st.Offer(id, "pane:p1", windowActor); err != nil {
		t.Fatal(err)
	}
	if r := runTaskCommand(st, windowActor, taskParams{Verb: "list", Filter: "mine"}); len(r.Tasks) != 1 {
		t.Fatalf("an offer to the window is mine: %+v", r)
	}
	if r := runTaskCommand(st, windowActor, taskParams{Verb: "claim", ID: id}); r.Error != "" || r.Task.ClaimedBy != windowActor {
		t.Fatalf("claim the offer: %+v", r)
	}
	if r := runTaskCommand(st, windowActor, taskParams{Verb: "handoff", ID: id, To: "@dave"}); r.Error != "" || r.Task.OfferedTo != "user:dave" {
		t.Fatalf("handoff: %+v", r)
	}
	if r := runTaskCommand(st, windowActor, taskParams{Verb: "nope"}); r.Error == "" {
		t.Fatal("unknown verb")
	}
}

// channels' review: a web hand-off target becomes a NATS subject only when it
// is a valid pane id; a second window's re-claim says it was already yours.
func TestRunTaskCommandValidatesAndReportsNoop(t *testing.T) {
	st := taskStoreForTest(t)
	r := runTaskCommand(st, windowActor, taskParams{Verb: "add", Title: "x"})
	id := r.Task.ID
	if r := runTaskCommand(st, windowActor, taskParams{Verb: "claim", ID: id}); r.Error != "" || r.Noop {
		t.Fatalf("first claim: %+v", r)
	}
	if r := runTaskCommand(st, windowActor, taskParams{Verb: "claim", ID: id}); r.Error != "" || !r.Noop {
		t.Fatalf("second window's claim must report noop: %+v", r)
	}
	for _, to := range []string{"pane:a.b>c", "pane:", "pane:*", "pane:x y"} {
		if r := runTaskCommand(st, windowActor, taskParams{Verb: "handoff", ID: id, To: to}); r.Error == "" {
			t.Errorf("handoff to %q accepted", to)
		}
	}
	if r := runTaskCommand(st, windowActor, taskParams{Verb: "handoff", ID: id, To: "@dave"}); r.Error != "" {
		t.Fatal(r.Error)
	}
	if r := runTaskCommand(st, windowActor, taskParams{Verb: "withdraw", ID: id}); r.Error != "" || r.Task.ClaimedBy != windowActor {
		t.Fatalf("withdraw: %+v", r)
	}
}

// SC-E2: start, archive and restore open panes, type scripts and remove worktrees, so the window asks the
// workspace for them. The owner door (the desktop app's private door) runs every one of them.
func TestTaskWorkspaceVerbsNeedTheOwnerDoor(t *testing.T) {
	now := time.Now()
	for _, v := range []string{"new", "start", "archive", "restore"} {
		if !taskWorkspaceVerb(v) {
			t.Errorf("%s is a workspace verb", v)
		}
		if why := taskWorkspaceGate(true, jwtClaims{}, "halil", v, now); why != "" {
			t.Errorf("%s refused from the owner door: %s", v, why)
		}
	}
	for _, v := range []string{"list", "claim", "done", "bogus"} {
		if taskWorkspaceVerb(v) {
			t.Errorf("%s is not a workspace verb", v)
		}
	}
	m := taskWorkspaceMsg(taskParams{Verb: "restore", ID: "t-0123456789ab", Title: "x", Setup: true, Sandbox: "default", NoScript: true})
	if m.Title != "x" || m.Verb != "restore" || m.ID != "t-0123456789ab" || !m.Setup || m.Sandbox != "default" || !m.NoScript {
		t.Fatalf("msg %+v", m)
	}
}

// C5-REMOTE (security-lead ledger 484): from a logged-in door (the phone) only new and archive run, only for a
// login issued to the session owner, and only within 12 hours of that login. Each refusal says which rule.
func TestTaskWorkspaceGateOnTheLoggedInDoor(t *testing.T) {
	now := time.Now()
	fresh := jwtClaims{Sub: "halil", Iat: now.Add(-time.Hour).Unix()}
	for _, tc := range []struct {
		name, verb, owner string
		login             jwtClaims
		want              string // refusal code; "" = allowed
	}{
		{"owner new", "new", "halil", fresh, ""},
		{"owner archive", "archive", "halil", fresh, ""},
		{"login just inside 12 h", "archive", "halil", jwtClaims{Sub: "halil", Iat: now.Add(-remoteTaskLoginMaxAge + time.Minute).Unix()}, ""},
		{"start stays owner-door", "start", "halil", fresh, "owner_door_only"},
		{"restore stays owner-door", "restore", "halil", fresh, "owner_door_only"},
		{"another user's login", "new", "halil", jwtClaims{Sub: "guest", Iat: fresh.Iat}, "not_session_owner"},
		{"no login", "archive", "halil", jwtClaims{}, "not_session_owner"},
		{"no web login configured", "new", "", fresh, "not_session_owner"},
		{"stale login", "new", "halil", jwtClaims{Sub: "halil", Iat: now.Add(-13 * time.Hour).Unix()}, "stale_login"},
		{"stale login archive", "archive", "halil", jwtClaims{Sub: "halil", Iat: now.Add(-remoteTaskLoginMaxAge - time.Minute).Unix()}, "stale_login"},
	} {
		why := taskWorkspaceGate(false, tc.login, tc.owner, tc.verb, now)
		if code := strings.SplitN(why, ":", 2)[0]; code != tc.want {
			t.Errorf("%s: gate = %q, want %q", tc.name, why, tc.want)
		}
	}
}

// The handler applies the gate with the connection's own login and the session's login username: a fresh owner
// login gets past it (here to the missing bus), a stale one and a start are refused, and nothing is broadcast.
func TestHandleTaskCommandGatesTheLoggedInDoor(t *testing.T) {
	s := &Server{hub: newHub(), logger: slog.Default()}
	s.SetCredentials(testCreds(t))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.hub.run(ctx)
	bystander := &wsClient{hub: s.hub, send: make(chan []byte, 4)}
	s.hub.register <- bystander
	now := time.Now()
	for _, tc := range []struct {
		name  string
		login jwtClaims
		verb  string
		want  string // error prefix
	}{
		{"fresh owner new", jwtClaims{Sub: "halil", Iat: now.Unix()}, "new", "the task board needs the session's message bus"},
		{"fresh owner archive", jwtClaims{Sub: "halil", Iat: now.Unix()}, "archive", "the task board needs the session's message bus"},
		{"stale owner", jwtClaims{Sub: "halil", Iat: now.Add(-13 * time.Hour).Unix()}, "new", "stale_login"},
		{"start", jwtClaims{Sub: "halil", Iat: now.Unix()}, "start", "owner_door_only"},
		{"other user", jwtClaims{Sub: "mallory", Iat: now.Unix()}, "archive", "not_session_owner"},
	} {
		c := &wsClient{hub: s.hub, send: make(chan []byte, 4), login: tc.login}
		s.hub.register <- c
		s.handleTaskCommand(c, json.RawMessage(`{"request_id":"r1","verb":"`+tc.verb+`","id":"t-0123456789ab","title":"x"}`))
		typ, d := reviewReply(t, c)
		if e, _ := d["error"].(string); typ != "task_reply" || !strings.HasPrefix(e, tc.want) || d["request_id"] != "r1" {
			t.Errorf("%s: %s %v, want error %q", tc.name, typ, d, tc.want)
		}
		s.hub.unregister <- c
	}
	select {
	case raw := <-bystander.send:
		t.Fatalf("a task reply was broadcast: %s", raw)
	default:
	}
}

// A /ws connection keeps the verified login it presented (the token subprotocol here, as the phone sends it), so
// the task gate sees who signed in and when; a forged token, no token, and the owner door keep none.
func TestConnLoginKeepsTheVerifiedLogin(t *testing.T) {
	creds := testCreds(t)
	s := &Server{hub: newHub(), logger: slog.Default()}
	s.SetCredentials(creds)
	issued := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	tok, err := deviceJWT(s, creds, issued, AccessTokenTTL)
	if err != nil {
		t.Fatal(err)
	}
	forged, err := signJWT([]byte("not-the-key-not-the-key-not-the-key"), creds.Username, issued, AccessTokenTTL)
	if err != nil {
		t.Fatal(err)
	}
	ctx := func(sub string) *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/ws", nil)
		if sub != "" {
			c.Request.Header.Set("Sec-WebSocket-Protocol", TokenSubprotocol+", "+TokenSubprotocolPrefix+sub)
		}
		return c
	}
	if got := s.connLogin(ctx(tok), false); got.Sub != creds.Username || got.Iat != issued.Unix() {
		t.Errorf("logged-in door: login = %+v, want %s issued %d", got, creds.Username, issued.Unix())
	}
	if got := s.connLogin(ctx(tok), true); got != (jwtClaims{}) {
		t.Errorf("owner door: login = %+v, want none", got)
	}
	if got := s.connLogin(ctx(forged), false); got != (jwtClaims{}) {
		t.Errorf("forged token: login = %+v, want none", got)
	}
	if got := s.connLogin(ctx(""), false); got != (jwtClaims{}) {
		t.Errorf("no token: login = %+v, want none", got)
	}
}
