// SPDX-License-Identifier: Apache-2.0

package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// MEM-HOSTED (design 128 section 12): a hosted mate's remember tool only
// forwards its input to the family gateway, and its memory block is read
// from there; no fact is kept in the container.

type fakeMemGateway struct {
	mu      sync.Mutex
	srv     *httptest.Server
	reads   int
	writes  []map[string]any
	auths   []string
	reply   string // the remember answer body
	status  int
	blockOf string
	turn    string // the memory answer's turn ("user" = the human's own message)
	// hold, when set, keeps a memory read waiting (after a send on arrived)
	// until it is closed.
	hold, arrived chan struct{}
}

// userTurn runs one human turn on m: the turn-start read, then a kept fact.
func userTurn(t *testing.T, m *MemoryTools) {
	t.Helper()
	m.Block(context.Background(), "hi")
	if out, _ := m.Remember().Execute(context.Background(), json.RawMessage(`{"text":"Has a dog."}`)); out.Content != "Remembered [f-1a2b]." {
		t.Fatalf("in the human's own turn: %+v", out)
	}
}

func newFakeMemGateway(t *testing.T) *fakeMemGateway {
	t.Helper()
	g := &fakeMemGateway{reply: `{"text":"Remembered [f-1a2b]."}`, status: 200, turn: "user", blockOf: "You have a short memory.\n\nWhat you remember:\n- [f-1a2b] Has a dog."}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		hold, arrived, turn := g.hold, g.arrived, g.turn
		if hold != nil && r.URL.Path == "/api/family/llm/v1/memory" {
			g.hold = nil // one read is held; the next ones answer at once
		}
		g.mu.Unlock()
		if hold != nil && r.URL.Path == "/api/family/llm/v1/memory" {
			arrived <- struct{}{}
			<-hold
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		g.auths = append(g.auths, r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/api/family/llm/v1/memory":
			g.reads++
			if body["avatar_id"] != "av-1" {
				w.WriteHeader(404)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"text": g.blockOf, "turn": turn})
		case "/api/family/llm/v1/tools/remember":
			g.writes = append(g.writes, body)
			w.WriteHeader(g.status)
			_, _ = io.WriteString(w, g.reply)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func memOn() (string, bool) { return "av-1", true }

func TestMemoryToolsOnlyForAFamilyGateway(t *testing.T) {
	g := newFakeMemGateway(t)
	if NewMemoryTools("https://api.example.com/v1", "k", memOn) != nil {
		t.Error("memory tools for an API that is not a family gateway")
	}
	if NewMemoryTools(g.srv.URL+"/api/family/llm", "", memOn) != nil {
		t.Error("memory tools without a key")
	}
	m := NewMemoryTools(g.srv.URL+"/api/family/llm", "rfk_test", memOn)
	if m == nil {
		t.Fatal("no memory tools for a family gateway with a key")
	}
	if r := m.Remember(); r == nil || r.Spec().Name != RememberToolName || !strings.Contains(string(r.Spec().Parameters), `"forget"`) {
		t.Fatalf("remember tool = %v", r)
	}
}

func TestRememberForwardsOnlyTheToolInput(t *testing.T) {
	g := newFakeMemGateway(t)
	m := NewMemoryTools(g.srv.URL+"/api/family/llm", "rfk_test", memOn)
	if m == nil {
		t.Fatal("no memory tools")
	}
	m.Block(context.Background(), "hi") // the turn start (H-1: says this is the human's turn)
	out, err := m.Remember().Execute(context.Background(), json.RawMessage(`{"op":"add","text":"Has a dog."}`))
	if err != nil || out.Content != "Remembered [f-1a2b]." || out.Error != "" {
		t.Fatalf("remember = %+v %v", out, err)
	}
	g.mu.Lock()
	w := g.writes[0]
	auth := g.auths[len(g.auths)-1]
	reads := g.reads
	g.mu.Unlock()
	var keys []string
	for k := range w {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if strings.Join(keys, ",") != "avatar_id,op,text" || w["avatar_id"] != "av-1" || w["text"] != "Has a dog." {
		t.Errorf("forwarded body %v, want only the tool input plus avatar_id av-1", w)
	}
	if auth != "Bearer rfk_test" {
		t.Errorf("authorization %q", auth)
	}
	if reads != 1 {
		t.Errorf("memory reads = %d, want 1 (the turn start only); the tool only forwards", reads)
	}
	// A refusal is the server's text; a failure never shows the body.
	g.mu.Lock()
	g.reply = `{"error":"Memory is full (10 facts)."}`
	g.mu.Unlock()
	if out, _ := m.Remember().Execute(context.Background(), json.RawMessage(`{"text":"x y"}`)); out.Error != "Memory is full (10 facts)." {
		t.Errorf("refusal = %+v", out)
	}
	g.mu.Lock()
	g.status, g.reply = 500, `{"text":"secret body"}`
	g.mu.Unlock()
	if out, _ := m.Remember().Execute(context.Background(), json.RawMessage(`{"text":"x y"}`)); out.Error == "" || strings.Contains(out.Error+out.Content, "secret body") {
		t.Errorf("a failed call = %+v", out)
	}
	off := NewMemoryTools(g.srv.URL+"/api/family/llm", "rfk_test", func() (string, bool) { return "av-1", false })
	if out, _ := off.Remember().Execute(context.Background(), json.RawMessage(`{"text":"x y"}`)); out.Error == "" {
		t.Errorf("a pane without memory forwarded a write: %+v", out)
	}
}

// 35150 H-2: the block is read at every turn start, so an API delete or a
// member join reaches the next hosted turn; H-3: no block or fact is logged.
func TestMemoryBlockReadEveryTurn(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	g := newFakeMemGateway(t)
	m := NewMemoryTools(g.srv.URL+"/api/family/llm", "rfk_test", memOn)
	if m == nil {
		t.Fatal("no memory tools")
	}
	for i := 0; i < 3; i++ {
		if b := m.Block(context.Background(), "hi"); b != g.blockOf {
			t.Fatalf("block %d = %q", i, b)
		}
	}
	if g.reads != 3 {
		t.Errorf("reads after 3 turns = %d, want 3 (every turn)", g.reads)
	}
	g.mu.Lock()
	g.blockOf = ""
	g.mu.Unlock()
	if b := m.Block(context.Background(), "hi"); b != "" {
		t.Errorf("after the server dropped the facts the next turn still has %q", b)
	}
	if _, err := m.Remember().Execute(context.Background(), json.RawMessage(`{"text":"Has a cat."}`)); err != nil {
		t.Fatal(err)
	}
	off := NewMemoryTools(g.srv.URL+"/api/family/llm", "rfk_test", func() (string, bool) { return "av-1", false })
	if b := off.Block(context.Background(), "hi"); b != "" || g.reads != 4 {
		t.Errorf("a pane without memory read %q (%d reads)", b, g.reads)
	}
	for _, s := range []string{"Has a dog.", "Has a cat."} {
		if strings.Contains(buf.String(), s) {
			t.Errorf("a fact reached the log: %q", s)
		}
	}
}

// 15521 MED-1: the key-carrying client never goes through an environment
// proxy (ProxyFromEnvironment skips loopback, so the transport itself is
// checked); LOW-1: a long gateway refusal is cut near 500 characters.
func TestMemoryClientHasNoProxyAndCapsRefusals(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	g := newFakeMemGateway(t)
	m := NewMemoryTools(g.srv.URL+"/api/family/llm", "rfk_test", memOn)
	if m == nil {
		t.Fatal("no memory tools")
	}
	tr, ok := m.client.Transport.(*http.Transport)
	if !ok || tr == nil || tr.Proxy != nil {
		t.Fatalf("transport %T (proxy set: %v), want an *http.Transport with Proxy nil", m.client.Transport, ok && tr != nil && tr.Proxy != nil)
	}
	g.mu.Lock()
	g.reply = `{"error":"` + strings.Repeat("x", 2000) + `"}`
	g.mu.Unlock()
	m.Block(context.Background(), "hi")
	out, _ := m.Remember().Execute(context.Background(), json.RawMessage(`{"text":"x y"}`))
	if out.Error == "" || out.Error == errMemoryOff || len(out.Error) > 520 {
		t.Errorf("refusal of %d characters, want at most ~500", len(out.Error))
	}
}

// 35150 H-1 (design 128 amend bae3986a): remember keeps a fact only in a turn
// the human's own message started; the gateway's turn-start read says which
// turn this is, and in any other (a sibling ask, reminder, briefing, intake
// mail, planner) the tool refuses in the pane and sends nothing.
func TestRememberOnlyInTheHumansOwnTurn(t *testing.T) {
	g := newFakeMemGateway(t)
	m := NewMemoryTools(g.srv.URL+"/api/family/llm", "rfk_test", memOn)
	if m == nil {
		t.Fatal("no memory tools")
	}
	if out, _ := m.Remember().Execute(context.Background(), json.RawMessage(`{"text":"Has a dog."}`)); out.Error != errMemoryOff {
		t.Errorf("before any turn-start read: %+v, want the refusal", out)
	}
	m.Block(context.Background(), "hi")
	if out, _ := m.Remember().Execute(context.Background(), json.RawMessage(`{"text":"Has a dog."}`)); out.Content != "Remembered [f-1a2b]." {
		t.Fatalf("in the human's own turn: %+v", out)
	}
	g.mu.Lock()
	g.turn = ""
	g.mu.Unlock()
	m.Block(context.Background(), "a reminder is due")
	if out, _ := m.Remember().Execute(context.Background(), json.RawMessage(`{"text":"Has a cat."}`)); out.Error != errMemoryOff {
		t.Errorf("in a turn the human did not start: %+v, want the refusal", out)
	}
	if len(g.writes) != 1 {
		t.Errorf("writes sent = %d, want 1 (only the human's turn)", len(g.writes))
	}
}

// 15526 LOW-1: while a turn-start read is still out, the previous turn's
// answer does not stand: after a user turn, a later turn whose read has not
// come back refuses remember in the pane and sends nothing.
func TestRememberRefusedWhileTheTurnReadIsOut(t *testing.T) {
	g := newFakeMemGateway(t)
	m := NewMemoryTools(g.srv.URL+"/api/family/llm", "rfk_test", memOn)
	if m == nil {
		t.Fatal("no memory tools")
	}
	m.Block(context.Background(), "hi")
	if out, _ := m.Remember().Execute(context.Background(), json.RawMessage(`{"text":"Has a dog."}`)); out.Content != "Remembered [f-1a2b]." {
		t.Fatalf("in the human's own turn: %+v", out)
	}
	hold, arrived := make(chan struct{}), make(chan struct{}, 1)
	g.mu.Lock()
	g.hold, g.arrived, g.turn = hold, arrived, ""
	g.mu.Unlock()
	done := make(chan struct{})
	go func() { m.Block(context.Background(), "a reminder is due"); close(done) }()
	<-arrived
	out, _ := m.Remember().Execute(context.Background(), json.RawMessage(`{"text":"Has a cat."}`))
	close(hold)
	<-done
	if out.Error != errMemoryOff {
		t.Errorf("with the next turn's read still out: %+v, want the refusal", out)
	}
	g.mu.Lock()
	n := len(g.writes)
	g.mu.Unlock()
	if n != 1 {
		t.Errorf("writes sent = %d, want 1 (the first turn only)", n)
	}
}

// cli-core MED (35150 H-1 gate): the gate is cleared at every turn start
// before anything can fail. (1) A turn whose pane lookup fails at the start
// (the tool's own lookup answers later) refuses remember; (2) a late read of
// an earlier human turn never opens a later turn.
func TestRememberGateClearedAtEveryTurnStart(t *testing.T) {
	g := newFakeMemGateway(t)
	var lookupDown bool
	var lmu sync.Mutex
	avatar := func() (string, bool) {
		lmu.Lock()
		defer lmu.Unlock()
		if lookupDown {
			lookupDown = false // only the turn-start lookup fails
			return "", false
		}
		return "av-1", true
	}
	m := NewMemoryTools(g.srv.URL+"/api/family/llm", "rfk_test", avatar)
	if m == nil {
		t.Fatal("no memory tools")
	}
	userTurn(t, m)
	lmu.Lock()
	lookupDown = true
	lmu.Unlock()
	m.Block(context.Background(), "a sibling asks")
	if out, _ := m.Remember().Execute(context.Background(), json.RawMessage(`{"text":"Has a cat."}`)); out.Error != errMemoryOff {
		t.Errorf("(1) turn-start lookup failed after a human turn: %+v, want the refusal", out)
	}

	// (2) turn N (human) is held; turn N+1 (not human) answers; then N lands.
	hold, arrived := make(chan struct{}), make(chan struct{}, 1)
	g.mu.Lock()
	g.hold, g.arrived, g.turn = hold, arrived, "user"
	g.mu.Unlock()
	done := make(chan struct{})
	go func() { m.Block(context.Background(), "hi"); close(done) }()
	<-arrived
	g.mu.Lock()
	g.turn = ""
	g.mu.Unlock()
	m.Block(context.Background(), "a reminder is due")
	close(hold)
	<-done
	if out, _ := m.Remember().Execute(context.Background(), json.RawMessage(`{"text":"Likes jazz."}`)); out.Error != errMemoryOff {
		t.Errorf("(2) a late read of an earlier human turn opened the gate: %+v", out)
	}
	g.mu.Lock()
	n := len(g.writes)
	g.mu.Unlock()
	if n != 1 {
		t.Errorf("writes sent = %d, want 1 (the first turn only)", n)
	}
}

// SC-E9 (AFFECTED treescan internal/localonly, 18:06Z): the memory client talks
// to the rysh server's family gateway, so in local-only mode it sends nothing:
// no turn-start read, no block, and remember refuses in the pane.
func TestMemoryToolsSendNothingInLocalOnlyMode(t *testing.T) {
	t.Setenv(localonly.EnvVar, "1")
	g := newFakeMemGateway(t)
	m := NewMemoryTools(g.srv.URL+"/api/family/llm", "rfk_test", memOn)
	if m == nil {
		t.Fatal("no memory tools")
	}
	if b := m.Block(context.Background(), "hi"); b != "" {
		t.Errorf("block in local-only mode = %q, want none", b)
	}
	if out, _ := m.Remember().Execute(context.Background(), json.RawMessage(`{"text":"Has a dog."}`)); out.Error == "" {
		t.Errorf("remember in local-only mode = %+v, want a refusal", out)
	}
	g.mu.Lock()
	n := g.reads + len(g.writes)
	g.mu.Unlock()
	if n != 0 {
		t.Errorf("local-only mode: %d calls reached the family gateway, want 0", n)
	}
}
