// SPDX-License-Identifier: Apache-2.0

package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/bustoken"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/session"
)

// SH-1 C2e (UK-4; T2 3496/3507 via 5b62aedb 17060/17107/17110, design root
// cli-core-records out/stages/sh1c2e/DESIGN.md): a bridged claude pane's own
// permission prompt reaches the pane's attention. `rysh hook emit` finds the
// session's bus by the session record under --rysh-dir (the bus token from the
// token dir) and publishes <session>.pane.<id>.hookattention (the subject the
// session's pane listens on: the daemon's prefix is its session name, and the
// hook process never set one), carrying only pane_id,
// raised and at (unix ms) (HC-4, HC-5): raised on a Notification that is a
// prompt (every type but the known non-prompt ones, LOW-9), cleared only on
// Stop and UserPromptSubmit (never PostToolUse, SubagentStop: HC-1, HC-1b).
// The raise goes out before hooks.yaml runs (HC-2); a bus that cannot be
// reached is one stderr line with no URL or token (HC-3); a pane id that is
// not a plain subject token sends nothing (LOW-8).

const hookAttentionTag = "MsgPaneHookAttention"

// hookSession is the test session's name: not the default subject prefix
// "rysh", so a hook that publishes under the default never reaches the pane.
const hookSession = "hk-sess"

// hookBus is a session bus for Emit: a token-guarded nats server on loopback,
// its token in a private HOME's token dir, and a session record naming its
// port in ryshDir.
type hookBus struct {
	nc      *nats.Conn
	ryshDir string
	session string
	port    int
	tok     string
}

func newHookBus(t *testing.T, hooksYAML string) *hookBus {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("RYSH_PANE", "")
	tok, err := bustoken.New()
	if err != nil {
		t.Fatal(err)
	}
	ns, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true, Authorization: tok})
	if err != nil {
		t.Fatal(err)
	}
	ns.Start()
	t.Cleanup(ns.Shutdown)
	if !ns.ReadyForConnections(5 * time.Second) {
		t.Fatal("nats server not ready")
	}
	port := ns.Addr().(*net.TCPAddr).Port
	if err := bustoken.Write(port, tok); err != nil {
		t.Fatal(err)
	}
	nc, err := nats.Connect("nats://127.0.0.1:"+strconv.Itoa(port), nats.Token(tok))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	b := &hookBus{nc: nc, ryshDir: writeConfig(t, hooksYAML), session: hookSession, port: port, tok: tok}
	writeSessionRecord(t, b.ryshDir, b.session, port)
	// The hook's own path, step by step, so a miss names the step and its error.
	store, err := session.NewStore(config.Config{SessionDir: filepath.Join(b.ryshDir, "sessions")})
	if err != nil {
		t.Fatalf("hook path: session registry: %v", err)
	}
	rec, err := store.Get(b.session)
	if err != nil || rec.NATSPort != port {
		t.Fatalf("hook path: session record port %d (%v), want %d", rec.NATSPort, err, port)
	}
	hc, err := bustoken.Dial(rec.NATSPort, nats.Timeout(hookAttentionTimeout), nats.MaxReconnects(0), nats.Name("rysh hook emit"))
	if err != nil {
		t.Fatalf("hook path: bustoken.Dial: %v", err)
	}
	hc.Close()
	return b
}

// writeSessionRecord writes the session record a daemon keeps for session
// under ryshDir/sessions, naming its bus port.
func writeSessionRecord(t *testing.T, ryshDir, session string, port int) {
	t.Helper()
	rec, _ := json.Marshal(map[string]any{"name": session, "path": ryshDir, "state": "detached", "pid": os.Getpid(), "nats_port": port})
	if err := os.MkdirAll(filepath.Join(ryshDir, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ryshDir, "sessions", session+".json"), rec, 0o644); err != nil {
		t.Fatal(err)
	}
}

// watch subscribes to every subject, so a message on a wrong subject is seen
// and named.
func (b *hookBus) watch(t *testing.T) *nats.Subscription {
	t.Helper()
	sub, err := b.nc.SubscribeSync(">")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.nc.Flush(); err != nil {
		t.Fatal(err)
	}
	return sub
}

// emit runs one hook call for pane with input and returns its exit code and stderr.
func (b *hookBus) emit(t *testing.T, pane, event, input string) (int, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := Emit(context.Background(), strings.NewReader(input), &out, &errb, EmitOptions{RyshDir: b.ryshDir, PaneID: pane, Session: b.session, Event: event})
	if errb.Len() > 0 {
		t.Logf("emit %s for pane %q: stderr %q", event, pane, errb.String()) // shown when a test fails
	}
	return code, errb.String()
}

func notification(typ, message string) string {
	m := map[string]any{"hook_event_name": "Notification", "session_id": "0f0f0f0f-0000-4000-8000-00000000c2e0", "message": message}
	if typ != "" {
		m["notification_type"] = typ
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func event(name string) string {
	return `{"hook_event_name":"` + name + `","session_id":"0f0f0f0f-0000-4000-8000-00000000c2e0","tool_name":"Bash","tool_input":{"command":"true"}}`
}

// wantHookAttention reads the next message on sub and wants it to be pane's
// hook attention with raised, sent between from and now.
func wantHookAttention(t *testing.T, sub *nats.Subscription, pane string, raised bool, from time.Time, what string) {
	t.Helper()
	m, err := sub.NextMsg(2 * time.Second)
	if err != nil {
		t.Fatalf("%s: no hook attention reached the bus (want raised=%v on %s.pane.%s.hookattention)", what, raised, hookSession, pane)
	}
	if m.Subject != hookSession+".pane."+pane+".hookattention" {
		t.Fatalf("%s: subject %q, want %s.pane.%s.hookattention", what, m.Subject, hookSession, pane)
	}
	var env struct {
		T string          `json:"t"`
		P json.RawMessage `json:"p"`
	}
	if err := json.Unmarshal(m.Data, &env); err != nil || env.T != hookAttentionTag {
		t.Fatalf("%s: envelope %s (%v), want type %s", what, m.Data, err, hookAttentionTag)
	}
	var p map[string]any
	if err := json.Unmarshal(env.P, &p); err != nil {
		t.Fatalf("%s: payload %s: %v", what, env.P, err)
	}
	if len(p) != 3 || p["pane_id"] != pane || p["raised"] != raised {
		t.Fatalf("%s: payload %s, want exactly pane_id %q, raised %v, at", what, env.P, pane, raised)
	}
	at, ok := p["at"].(float64)
	if !ok || int64(at) < from.UnixMilli() || int64(at) > time.Now().UnixMilli() {
		t.Fatalf("%s: at %v, want the send time in unix ms (from %d)", what, p["at"], from.UnixMilli())
	}
}

// wantNoHookAttention fails if anything reaches the pane subjects within d.
func wantNoHookAttention(t *testing.T, sub *nats.Subscription, d time.Duration, what string) {
	t.Helper()
	if m, err := sub.NextMsg(d); err == nil {
		t.Fatalf("%s: %s reached the bus: %s", what, m.Subject, m.Data)
	}
}

func TestHookAttentionRaisesOnAPermissionPrompt(t *testing.T) {
	b := newHookBus(t, "")
	sub := b.watch(t)
	for _, typ := range []string{"permission_prompt", "elicitation_dialog", "a_type_claude_adds_later", ""} {
		from := time.Now()
		code, _ := b.emit(t, "p1", "Notification", notification(typ, "Claude needs your permission to use Bash SECRET-C2E-TEXT"))
		if code != 0 {
			t.Fatalf("type %q: exit %d, want 0", typ, code)
		}
		wantHookAttention(t, sub, "p1", true, from, "type "+strconv.Quote(typ))
	}
}

// HC-5: the message never carries the notification's text.
func TestHookAttentionCarriesNoNotificationText(t *testing.T) {
	b := newHookBus(t, "")
	sub := b.watch(t)
	b.emit(t, "p1", "Notification", notification("permission_prompt", "Claude needs your permission to use Bash SECRET-C2E-TEXT"))
	m, err := sub.NextMsg(2 * time.Second)
	if err != nil {
		t.Fatal("no hook attention reached the bus")
	}
	if strings.Contains(string(m.Data), "SECRET-C2E-TEXT") || strings.Contains(string(m.Data), "permission") {
		t.Fatalf("hook attention carries the notification text: %s", m.Data)
	}
}

// LOW-9: only the known non-prompt notifications raise nothing.
func TestHookAttentionNotForNonPromptNotifications(t *testing.T) {
	b := newHookBus(t, "")
	sub := b.watch(t)
	for _, typ := range []string{"idle_prompt", "auth_success"} {
		b.emit(t, "p1", "Notification", notification(typ, "Claude is waiting for your input"))
	}
	from := time.Now()
	b.emit(t, "p1", "Notification", notification("permission_prompt", "Claude needs your permission to use Bash"))
	wantHookAttention(t, sub, "p1", true, from, "a permission prompt after idle_prompt and auth_success (which send nothing)")
}

// HC-1, HC-1b: a parallel or subagent tool call ends while the main prompt
// still waits, so PostToolUse, SubagentStop and PreToolUse clear nothing;
// Stop and UserPromptSubmit do.
func TestHookAttentionClearsOnlyOnTurnEvents(t *testing.T) {
	b := newHookBus(t, "")
	sub := b.watch(t)
	from := time.Now()
	b.emit(t, "p1", "Notification", notification("permission_prompt", "Claude needs your permission to use Bash"))
	wantHookAttention(t, sub, "p1", true, from, "the raise")
	for _, ev := range []string{"PostToolUse", "SubagentStop", "PreToolUse"} {
		if code, _ := b.emit(t, "p1", ev, event(ev)); code != 0 {
			t.Fatalf("%s: exit %d, want 0", ev, code)
		}
		wantNoHookAttention(t, sub, 300*time.Millisecond, ev)
	}
	for _, ev := range []string{"Stop", "UserPromptSubmit"} {
		from := time.Now()
		if code, _ := b.emit(t, "p1", ev, event(ev)); code != 0 {
			t.Fatalf("%s: exit %d, want 0", ev, code)
		}
		wantHookAttention(t, sub, "p1", false, from, ev)
	}
}

// LOW-8: the pane id goes into a subject only as one plain token; claude's
// session id is never taken for a pane.
func TestHookAttentionNeedsAPlainPaneID(t *testing.T) {
	b := newHookBus(t, "")
	sub := b.watch(t)
	for _, pane := range []string{"", "p.1", "p*", "p>", "p 1", "p\t1"} {
		b.emit(t, pane, "Notification", notification("permission_prompt", "Claude needs your permission to use Bash"))
	}
	from := time.Now()
	b.emit(t, "pane-7_x", "Notification", notification("permission_prompt", "Claude needs your permission to use Bash"))
	wantHookAttention(t, sub, "pane-7_x", true, from, "a plain pane id after the refused ones (which send nothing)")
}

// HC-2: the raise is on the bus before the workspace's on-needs-you hooks run.
func TestHookAttentionRaisedBeforeHooksRun(t *testing.T) {
	needBash(t)
	b := newHookBus(t, "hooks:\n  on-needs-you:\n    - run: 'sleep 3'\n")
	sub := b.watch(t)
	done := make(chan struct{})
	from := time.Now()
	go func() {
		defer close(done)
		b.emit(t, "p1", "Notification", notification("permission_prompt", "Claude needs your permission to use Bash"))
	}()
	m, err := sub.NextMsg(2 * time.Second)
	if err != nil {
		<-done
		t.Fatal("no hook attention within 2 s, while on-needs-you sleeps 3 s: the raise waited for hooks.yaml")
	}
	select {
	case <-done:
		t.Fatalf("Emit returned before the raise was read (%s): on-needs-you did not run", m.Subject)
	default:
	}
	if m.Subject != hookSession+".pane.p1.hookattention" || time.Since(from) > 2*time.Second {
		<-done
		t.Fatalf("raise %s after %v", m.Subject, time.Since(from))
	}
	<-done
}

// HC-3: a bus that cannot be reached changes no exit code and says so in one
// line that names neither the bus URL nor its token.
func TestHookAttentionBusDownKeepsExitCodes(t *testing.T) {
	b := newHookBus(t, "")
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := l.Addr().(*net.TCPAddr).Port
	l.Close()
	if err := bustoken.Write(dead, b.tok); err != nil {
		t.Fatal(err)
	}
	writeSessionRecord(t, b.ryshDir, b.session, dead)
	code, stderr := b.emit(t, "p1", "Notification", notification("permission_prompt", "Claude needs your permission to use Bash"))
	if code != 0 {
		t.Fatalf("Notification exit %d with the bus down, want 0", code)
	}
	if strings.Count(stderr, "rysh hook: attention not sent") != 1 {
		t.Fatalf("stderr %q, want one line \"rysh hook: attention not sent: ...\"", stderr)
	}
	for _, leak := range []string{"nats://", "127.0.0.1", strconv.Itoa(dead), b.tok} {
		if strings.Contains(stderr, leak) {
			t.Fatalf("stderr names the bus (%q): %q", leak, stderr)
		}
	}
	for _, ev := range []string{"Stop", "UserPromptSubmit", "PreToolUse", "PostToolUse"} {
		if code, _ := b.emit(t, "p1", ev, event(ev)); code != 0 {
			t.Fatalf("%s exit %d with the bus down, want 0", ev, code)
		}
	}
}
