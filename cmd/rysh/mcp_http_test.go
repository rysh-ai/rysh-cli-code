// SPDX-License-Identifier: Apache-2.0

package main

// T3-5: `rysh mcp serve --http` — the same tools over MCP Streamable HTTP on a
// loopback address, a per-session bearer token kept in a 0600 file, a stream
// of pane-state events, webhooks, and the stop_pane write.

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/mcpserve"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// --- stop_pane -------------------------------------------------------------------

func TestMCPStopPaneGatesThenInterruptsTheTurn(t *testing.T) {
	f := fixtureSession()
	tools := mcpserve.New(f, true)
	out, text, isErr := callTool(t, tools, "stop_pane", `{"pane":"builder"}`)
	if isErr {
		t.Fatalf("stop_pane: %s", text)
	}
	if len(f.gates) != 1 || f.gates[0].Tool != "stop_pane" || f.gates[0].Target != "p-busy" || f.gates[0].Caller != "mcp" {
		t.Fatalf("gate = %+v", f.gates)
	}
	// An agent CLI's turn stops on Esc (the key ##ansa interrupt sends).
	if len(f.stops) != 1 || f.stops[0] != "p-busy|1b" {
		t.Fatalf("stops = %v, want [p-busy|1b]", f.stops)
	}
	if out["stopped"] != true || out["key"] != "esc" {
		t.Fatalf("answer = %s", text)
	}
	// A shell's or a program's foreground job stops on Ctrl-C.
	if _, text, isErr := callTool(t, tools, "stop_pane", `{"pane":"p-make"}`); isErr {
		t.Fatalf("stop_pane program: %s", text)
	}
	if len(f.stops) != 2 || f.stops[1] != "p-make|03" {
		t.Fatalf("stops = %v, want p-make|03 second", f.stops)
	}
}

func TestMCPStopPaneRefusedByGateNeverInterrupts(t *testing.T) {
	f := fixtureSession()
	f.gateResp = &msg.MsgCLIResponse{OK: false, Error: "policy: mcp_stop_pane requires approval by approval.always_gate[0]; MCP calls are never auto-approved"}
	_, text, isErr := callTool(t, mcpserve.New(f, true), "stop_pane", `{"pane":"builder"}`)
	if !isErr || !strings.Contains(text, "always_gate") {
		t.Fatalf("refused stop: isErr=%v text=%q", isErr, text)
	}
	if len(f.stops) != 0 {
		t.Fatalf("a refused gate still interrupted: %v", f.stops)
	}
}

// --- events ------------------------------------------------------------------------

func TestMCPPaneEventsDiff(t *testing.T) {
	prev := map[string]mcpserve.PaneView{
		"a": {Pane: "a", Kind: "claude", State: "working"},
		"b": {Pane: "b", Kind: "shell", State: "idle"},
		"c": {Pane: "c", Kind: "shell", State: "idle"},
	}
	cur := map[string]mcpserve.PaneView{
		"a": {Pane: "a", Kind: "claude", State: "idle"},
		"b": {Pane: "b", Kind: "shell", State: "idle"},
		"d": {Pane: "d", Kind: "codex", State: "needs-you", Reason: "approval"},
	}
	evs := mcpserve.DiffPanes(prev, cur)
	var got []string
	for _, e := range evs {
		got = append(got, e.Type+":"+e.Pane+":"+e.From+">"+e.To)
	}
	want := "pane_state:a:working>idle,pane_added:d:>needs-you,pane_removed:c:idle>"
	if strings.Join(got, ",") != want {
		t.Fatalf("diff = %s, want %s", strings.Join(got, ","), want)
	}
	if len(mcpserve.DiffPanes(cur, cur)) != 0 {
		t.Fatalf("no change must give no event")
	}
}

func TestMCPHubEmitsStateChangesOnlyWhileSubscribed(t *testing.T) {
	f := fixtureSession()
	tools := mcpserve.New(f, true)
	hub := mcpserve.NewHub(tools, 10*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go hub.Run(ctx)

	evs, stop := hub.Subscribe()
	defer stop()
	// Let the hub take its baseline, then the reviewer starts working.
	time.Sleep(60 * time.Millisecond)
	f.mu.Lock()
	f.screens["p-quiet"] = &msg.MsgPaneVTReply{PaneID: "p-quiet", Interactive: true, Screen: []string{"* Working… (esc to interrupt)"}}
	f.mu.Unlock()
	select {
	case e := <-evs:
		if e.Type != "pane_state" || e.Pane != "p-quiet" || e.From != "idle" || e.To != "working" || e.Name != "reviewer" || e.Kind != "claude" {
			t.Fatalf("event = %+v", e)
		}
		b, _ := json.Marshal(e)
		if strings.Contains(string(b), "Working") || strings.Contains(string(b), "never-shown") {
			t.Fatalf("an event carried screen or history text: %s", b)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no pane_state event after the screen changed")
	}
}

// --- webhooks ---------------------------------------------------------------------

func TestMCPWebhookURLRules(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://hooks.example.com/rysh":    true,
		"http://127.0.0.1:9000/hook":        true,
		"http://localhost:9000/hook":        true,
		"http://[::1]:9000/hook":            true,
		"http://hooks.example.com/rysh":     false, // plain http off the machine
		"https://user:pw@hooks.example.com": false, // credentials in the URL
		"ftp://hooks.example.com":           false,
		"hooks.example.com":                 false,
		"":                                  false,
	} {
		err := mcpserve.ValidateWebhookURL(raw)
		if (err == nil) != ok {
			t.Errorf("ValidateWebhookURL(%q) err=%v, want ok=%v", raw, err, ok)
		}
	}
}

func TestMCPWebhookPostsSignedEventAndRetries(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	var mu sync.Mutex
	var bodies [][]byte
	var sigs []string
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		bodies = append(bodies, b)
		sigs = append(sigs, r.Header.Get("X-Rysh-Signature"))
	}))
	defer srv.Close()

	wh := &mcpserve.Webhook{URL: srv.URL + "/hook", Secret: secret, Client: srv.Client(), Tries: 3, Backoff: time.Millisecond}
	ev := mcpserve.Event{Type: "pane_state", Pane: "p-1", From: "working", To: "idle", Time: time.Unix(0, 0).UTC()}
	if err := wh.Deliver(context.Background(), ev); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 || len(bodies) != 1 {
		t.Fatalf("calls=%d bodies=%d, want a retry after the 503", calls, len(bodies))
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(bodies[0])
	if want := "sha256=" + hex.EncodeToString(mac.Sum(nil)); sigs[0] != want {
		t.Fatalf("signature = %q, want %q", sigs[0], want)
	}
	var got mcpserve.Event
	if err := json.Unmarshal(bodies[0], &got); err != nil || got.Pane != "p-1" || got.To != "idle" {
		t.Fatalf("body = %s (%v)", bodies[0], err)
	}
}

func TestMCPWebhookDoesNotFollowRedirects(t *testing.T) {
	hit := false
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer target.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redir.Close()
	wh := &mcpserve.Webhook{URL: redir.URL, Secret: []byte("s"), Tries: 1}
	if err := wh.Deliver(context.Background(), mcpserve.Event{Type: "pane_state"}); err == nil {
		t.Fatal("a redirect answer must fail the delivery")
	}
	if hit {
		t.Fatal("the webhook followed a redirect")
	}
}

// --- HTTP transport --------------------------------------------------------------

func TestMCPHTTPListenMustBeLoopback(t *testing.T) {
	for addr, ok := range map[string]bool{
		"127.0.0.1:0":    true,
		"127.0.0.1:7739": true,
		"[::1]:0":        true,
		"localhost:0":    true,
		"0.0.0.0:7739":   false,
		":7739":          false,
		"192.168.1.5:0":  false,
		"[::]:0":         false,
		"example.com:80": false,
		"127.0.0.1":      false,
	} {
		_, err := mcpHTTPListenAddr(addr)
		if (err == nil) != ok {
			t.Errorf("mcpHTTPListenAddr(%q) err=%v, want ok=%v", addr, err, ok)
		}
	}
}

func TestMCPHTTPStateFileIsPrivateAndReused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s", "mcp-http.json")
	a, err := loadMCPHTTPState(path, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Token) < 64 || len(a.WebhookSecret) < 64 || a.Token == a.WebhookSecret {
		t.Fatalf("token/secret not 32 random bytes each")
	}
	if runtime.GOOS == "windows" {
		// No POSIX bits there: privfile writes it owner-only by ACL.
		if err := privfile.Check(path); err != nil {
			t.Fatalf("state file not owner-only: %v", err)
		}
	} else if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("state file mode = %v (%v), want 0600", st.Mode().Perm(), err)
	}
	b, err := loadMCPHTTPState(path, false)
	if err != nil || b.Token != a.Token {
		t.Fatalf("second load did not reuse the token")
	}
	c, err := loadMCPHTTPState(path, true)
	if err != nil || c.Token == a.Token || c.WebhookSecret == a.WebhookSecret {
		t.Fatalf("--rotate-token did not replace the token and secret")
	}
}

type httpFixture struct {
	f     *fakeSession
	srv   *httptest.Server
	token string
	hub   *mcpserve.Hub
}

func newHTTPFixture(t *testing.T, allowWrite bool) *httpFixture {
	t.Helper()
	f := fixtureSession()
	tools := newMCPTools(f, allowWrite, true)
	hub := mcpserve.NewHub(tools, 10*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go hub.Run(ctx)
	token := strings.Repeat("ab", 32)
	h := mcpHTTPHandler(stdioMCPServer{
		name:        "rysh",
		tools:       func() any { return tools.Specs() },
		call:        tools.Call,
		callTimeout: 5 * time.Second,
		versions:    mcpHTTPProtocolVersions,
	}, token, hub)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &httpFixture{f: f, srv: srv, token: token, hub: hub}
}

func (x *httpFixture) post(t *testing.T, body string, mutate func(*http.Request)) (*http.Response, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, x.srv.URL+"/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+x.token)
	if mutate != nil {
		mutate(req)
	}
	resp, err := x.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return resp, out
}

func TestMCPHTTPRefusesWithoutTheToken(t *testing.T) {
	x := newHTTPFixture(t, true)
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"send_input","arguments":{"pane":"p-shell","input":"ls"}}}`
	for name, mutate := range map[string]func(*http.Request){
		"no header":    func(r *http.Request) { r.Header.Del("Authorization") },
		"wrong token":  func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+strings.Repeat("cd", 32)) },
		"not bearer":   func(r *http.Request) { r.Header.Set("Authorization", "Basic "+x.token) },
		"token prefix": func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+x.token[:10]) },
	} {
		resp, _ := x.post(t, body, mutate)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", name, resp.StatusCode)
		}
	}
	if len(x.f.gates)+len(x.f.sends) != 0 {
		t.Fatalf("an unauthenticated call reached the session: gates=%v sends=%v", x.f.gates, x.f.sends)
	}
}

func TestMCPHTTPRefusesForeignOriginAndHost(t *testing.T) {
	x := newHTTPFixture(t, false)
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	for name, mutate := range map[string]func(*http.Request){
		"foreign origin": func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") },
		"foreign host":   func(r *http.Request) { r.Host = "evil.example:80" },
	} {
		resp, _ := x.post(t, body, mutate)
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", name, resp.StatusCode)
		}
	}
	resp, _ := x.post(t, body, func(r *http.Request) { r.Header.Set("Origin", "http://localhost:3000") })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("loopback origin: status %d, want 200", resp.StatusCode)
	}
}

func TestMCPHTTPInitializeListAndCall(t *testing.T) {
	x := newHTTPFixture(t, false)
	resp, out := x.post(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`, nil)
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("initialize: status %d type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	res, _ := out["result"].(map[string]any)
	if res["protocolVersion"] != "2025-06-18" {
		t.Fatalf("initialize did not agree the client's version: %v", out)
	}
	resp, _ = x.post(t, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("notification: status %d, want 202", resp.StatusCode)
	}
	_, out = x.post(t, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, nil)
	b, _ := json.Marshal(out)
	if !strings.Contains(string(b), `"list_panes"`) || strings.Contains(string(b), `"send_input"`) {
		t.Fatalf("read-only tools/list over HTTP: %s", b)
	}
	_, out = x.post(t, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_panes","arguments":{}}}`, nil)
	b, _ = json.Marshal(out)
	if !strings.Contains(string(b), "p-busy") || strings.Contains(string(b), "never-shown") {
		t.Fatalf("list_panes over HTTP: %s", b)
	}
}

func TestMCPHTTPWriteRefusedByPolicyNeverRuns(t *testing.T) {
	// T3-5 "ahead": a write the policy gates is refused over HTTP too, audited
	// by the daemon gate, and never reaches the pane.
	x := newHTTPFixture(t, true)
	x.f.gateResp = &msg.MsgCLIResponse{OK: false, Error: "policy: mcp_send_input requires approval by approval.always_gate[0]; MCP calls are never auto-approved"}
	for _, call := range []string{
		`{"name":"send_input","arguments":{"pane":"p-shell","input":"ls"}}`,
		`{"name":"start_pane","arguments":{"kind":"claude","prompt":"hi"}}`,
		`{"name":"stop_pane","arguments":{"pane":"builder"}}`,
	} {
		_, out := x.post(t, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":`+call+`}`, nil)
		res, _ := out["result"].(map[string]any)
		if res["isError"] != true {
			t.Fatalf("gated %s ran: %v", call, out)
		}
	}
	if len(x.f.gates) != 3 {
		t.Fatalf("gate asked %d times, want 3 (every write asks)", len(x.f.gates))
	}
	if len(x.f.sends)+len(x.f.commands)+len(x.f.stops) != 0 {
		t.Fatalf("a refused write acted: sends=%v commands=%v stops=%v", x.f.sends, x.f.commands, x.f.stops)
	}
}

func TestMCPHTTPWriteAbsentWithoutAllowWrite(t *testing.T) {
	x := newHTTPFixture(t, false)
	_, out := x.post(t, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"send_input","arguments":{"pane":"p-shell","input":"ls"}}}`, nil)
	res, _ := out["result"].(map[string]any)
	if res["isError"] != true || len(x.f.gates)+len(x.f.sends) != 0 {
		t.Fatalf("read-only HTTP server ran a write: %v gates=%v sends=%v", out, x.f.gates, x.f.sends)
	}
}

func TestMCPHTTPEventStreams(t *testing.T) {
	x := newHTTPFixture(t, false)
	for _, tc := range []struct{ path, want string }{
		{"/events", `"type":"pane_state"`},
		{"/mcp", `"method":"notifications/rysh/pane_state"`},
	} {
		t.Run(strings.TrimPrefix(tc.path, "/"), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, x.srv.URL+tc.path, nil)
			req.Header.Set("Accept", "text/event-stream")
			req.Header.Set("Authorization", "Bearer "+x.token)
			resp, err := x.srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
				t.Fatalf("status %d type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
			}
			go func() {
				// The hub's baseline comes first; flip the reviewer's state until a line arrives.
				for i := 0; ctx.Err() == nil; i++ {
					screen := []string{"> "}
					if i%2 == 0 {
						screen = []string{"* Working… (esc to interrupt)"}
					}
					x.f.mu.Lock()
					x.f.screens["p-quiet"] = &msg.MsgPaneVTReply{PaneID: "p-quiet", Interactive: true, Screen: screen}
					x.f.mu.Unlock()
					time.Sleep(50 * time.Millisecond)
				}
			}()
			sc := bufio.NewScanner(resp.Body)
			for sc.Scan() {
				line := sc.Text()
				if strings.HasPrefix(line, "data: ") && strings.Contains(line, tc.want) && strings.Contains(line, "p-quiet") {
					return
				}
			}
			t.Fatalf("no %s line on %s (%v)", tc.want, tc.path, sc.Err())
		})
	}
}

func TestMCPHeadersRefusesATerminal(t *testing.T) {
	// The token never lands on a pane's screen: `rysh mcp headers` prints only
	// into a pipe (Claude Code's headersHelper), never to a terminal.
	if err := writeMCPHeaders(io.Discard, true, strings.Repeat("ab", 32)); err == nil {
		t.Fatal("headers printed to a terminal")
	}
	var b strings.Builder
	if err := writeMCPHeaders(&b, false, strings.Repeat("ab", 32)); err != nil {
		t.Fatal(err)
	}
	var h map[string]string
	if err := json.Unmarshal([]byte(b.String()), &h); err != nil || h["Authorization"] != "Bearer "+strings.Repeat("ab", 32) {
		t.Fatalf("headers = %q (%v)", b.String(), err)
	}
}

// SD-1 (security-lead ledger 1054): the token is out of a sandboxed agent's
// reach only because the sandbox hides the rysh dir. A session dir outside it
// (session.dir, RYSH_SESSION_DIR) would put the token where the agent can read
// it, so --http refuses to start there.
func TestMCPHTTPTokenDirMustBeInsideTheRyshDir(t *testing.T) {
	root := t.TempDir()
	rysh := filepath.Join(root, ".rysh")
	outside := filepath.Join(root, "elsewhere")
	for _, d := range []string{filepath.Join(rysh, "sessions"), outside} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(rysh, "sessions-link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sessionDir, ryshDir string
		ok                        bool
	}{
		{"inside", filepath.Join(rysh, "sessions"), rysh, true},
		{"inside, not yet made", filepath.Join(rysh, "sessions", "new"), rysh, true},
		{"outside", outside, rysh, false},
		{"sibling with the same prefix", rysh + "2/sessions", rysh, false},
		{"symlink out of the rysh dir", link, rysh, false},
		{"no rysh dir known", filepath.Join(rysh, "sessions"), "", false},
		{"no session dir", "", rysh, false},
	} {
		err := mcpHTTPTokenDirHidden(tc.sessionDir, tc.ryshDir)
		if (err == nil) != tc.ok {
			t.Errorf("%s: err=%v, want ok=%v", tc.name, err, tc.ok)
		}
	}
}

// EV-2: the docs list what an event (and so a webhook body) carries; this
// pins the fields so the list stays true.
func TestMCPEventFieldsAreTheDocumentedOnes(t *testing.T) {
	b, err := json.Marshal(mcpserve.Event{Type: "pane_state", Pane: "p", Name: "n", Kind: "k", From: "a", To: "b", Reason: "r", Time: time.Unix(0, 0).UTC()})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if got, want := strings.Join(keys, ","), "from,kind,name,pane,reason,time,to,type"; got != want {
		t.Fatalf("event fields = %s, want %s (update docs/mcp-serve.md with any change)", got, want)
	}
	wintest.NeedRepoFile(t, filepath.Join("..", "..", "docs", "mcp-serve.md"))
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "mcp-serve.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(doc), "given-name or title") {
		t.Fatal("docs/mcp-serve.md does not say events and webhook bodies carry the pane's given-name or title")
	}
}

// AU-2 (security-lead ledger 1054): the daemon's audit line says a write came
// over HTTP, so a write by some local client holding the token is told apart
// from one by the pane's own stdio MCP agent.
func TestMCPHTTPWriteIsAuditedAsMCPHTTP(t *testing.T) {
	x := newHTTPFixture(t, true)
	_, out := x.post(t, `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"stop_pane","arguments":{"pane":"builder"}}}`, nil)
	if res, _ := out["result"].(map[string]any); res["isError"] == true {
		t.Fatalf("stop_pane over HTTP failed: %v", res)
	}
	if len(x.f.gates) != 1 || x.f.gates[0].Caller != "mcp-http" {
		t.Fatalf("gate requests = %+v, want one with caller mcp-http", x.f.gates)
	}

	f := fixtureSession()
	stdio := newMCPTools(f, true, false)
	if text, isErr := stdio.Call(context.Background(), "stop_pane", json.RawMessage(`{"pane":"builder"}`)); isErr {
		t.Fatalf("stdio stop_pane failed: %s", text)
	}
	if len(f.gates) != 1 || f.gates[0].Caller != "mcp" {
		t.Fatalf("stdio gate requests = %+v, want one with caller mcp", f.gates)
	}
}

// T3-5b AW-4 (security-lead ledger 1078): an approval pane is never a write
// target, so an MCP client cannot answer its own (or anyone's) approval; and
// its given-name, which carries the answer subject, is never shown.
func TestMCPApprovalPaneIsNeverAWriteTarget(t *testing.T) {
	f := fixtureSession()
	g := &f.snap.Tabs[0].Lanes[0].PaneGroups[0]
	g.Panes = append(g.Panes, domain.PaneSnapshot{ID: "p-appr", Title: "Approval from [pane-1]", PaneType: "approval", Mode: "approval",
		GivenName: "req-1\x1frysh.s1.pane.p-shell.approval.mcp.0123456789abcdef0123456789abcdef"})
	for _, tools := range []*mcpserve.Tools{newMCPTools(f, true, true), newMCPTools(f, true, false), mcpserve.New(f, true)} {
		for _, call := range [][2]string{
			{"send_input", `{"pane":"p-appr","input":"y"}`},
			{"stop_pane", `{"pane":"p-appr"}`},
			{"send_input", `{"pane":"Approval from [pane-1]","input":"y"}`},
		} {
			if _, text, isErr := callTool(t, tools, call[0], call[1]); !isErr || !strings.Contains(text, "approval pane") {
				t.Fatalf("%s %s: isErr=%v %s", call[0], call[1], isErr, text)
			}
		}
		out, text, _ := callTool(t, tools, "list_panes", `{}`)
		if strings.Contains(text, "approval.mcp") || strings.Contains(text, "req-1") {
			t.Fatalf("list_panes shows an approval pane's answer subject: %s", text)
		}
		_ = out
	}
	if len(f.gates)+len(f.sends)+len(f.stops) != 0 {
		t.Fatalf("an approval-pane target reached the gate or the pane: gates %d sends %d stops %d", len(f.gates), len(f.sends), len(f.stops))
	}
	if got := mcpserve.PaneLabelForEvents(g.Panes[len(g.Panes)-1]); strings.Contains(got, "approval.mcp") {
		t.Fatalf("event name for an approval pane = %q", got)
	}
}

// T3-5b AW-2: with wait_approval the write runs only when the session's
// answer names the digest of exactly the call that was shown and approved.
func TestMCPWaitApprovalRunsOnlyTheApprovedBytes(t *testing.T) {
	f := fixtureSession()
	tools := newMCPTools(f, true, true)
	args := `{"pane":"builder","wait_approval":true}`
	f.gateResp = &msg.MsgCLIResponse{OK: true, Output: msg.MCPGateDigest("stop_pane", "p-busy", json.RawMessage(args), "")}
	if _, text, isErr := callTool(t, tools, "stop_pane", args); isErr {
		t.Fatalf("approved stop_pane: %s", text)
	}
	if len(f.gates) != 1 || !f.gates[0].WaitApproval || len(f.stops) != 1 {
		t.Fatalf("gates %+v stops %v", f.gates, f.stops)
	}
	f.gateResp = &msg.MsgCLIResponse{OK: true, Output: msg.MCPGateDigest("stop_pane", "p-quiet", json.RawMessage(`{"pane":"reviewer","wait_approval":true}`), "")}
	if _, text, isErr := callTool(t, tools, "stop_pane", args); !isErr || !strings.Contains(text, "not the write") {
		t.Fatalf("digest mismatch ran: isErr=%v %s", isErr, text)
	}
	f.gateResp = &msg.MsgCLIResponse{OK: true}
	if _, text, isErr := callTool(t, tools, "stop_pane", args); !isErr {
		t.Fatalf("an approval answer without a digest ran: %s", text)
	}
	if len(f.stops) != 1 {
		t.Fatalf("stops = %v, want only the approved one", f.stops)
	}
	// Without the flag nothing changes: a plain OK runs, no digest needed.
	if _, text, isErr := callTool(t, tools, "stop_pane", `{"pane":"builder"}`); isErr || f.gates[len(f.gates)-1].WaitApproval {
		t.Fatalf("plain stop_pane: isErr=%v %s", isErr, text)
	}
}

// The hosted agent API (CW-C3) is built with mcpserve.New and is not offered
// a wait: only the local servers (stdio and --http) are.
func TestMCPWaitApprovalOnlyOnTheLocalServers(t *testing.T) {
	f := fixtureSession()
	has := func(tools *mcpserve.Tools) bool {
		b, _ := json.Marshal(tools.Specs())
		return strings.Contains(string(b), "wait_approval")
	}
	if !has(newMCPTools(f, true, true)) || !has(newMCPTools(f, true, false)) {
		t.Fatal("the local MCP servers do not offer wait_approval")
	}
	if has(mcpserve.New(f, true)) {
		t.Fatal("the hosted agent API tool set offers wait_approval")
	}
	if _, text, isErr := callTool(t, mcpserve.New(f, true), "stop_pane", `{"pane":"builder","wait_approval":true}`); !isErr || len(f.stops) != 0 {
		t.Fatalf("wait_approval on a tool set without it: isErr=%v %s", isErr, text)
	}
}
