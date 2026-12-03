// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package courier

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// N3-CX Codex (out/n3/N3-CX-codex-steer-design.md, root a88a0fedd): a pane
// launched with ##codex --steerable runs its TUI on a rysh-owned codex
// app-server (unix socket in a 0700 dir). The courier steers a running turn
// with the documented turn/steer, guarded by expectedTurnId; with no turn in
// progress, or any failure, it falls back to `codex queue` (next turn).

type fakeCodexServer struct {
	mu      sync.Mutex
	methods []string
	steer   map[string]any
	origin  bool
}

func (f *fakeCodexServer) saw() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.methods...)
}

// codexAppServer serves one fake app-server on a fresh unix socket. status is
// the newest turn's status ("" = no turns); steerErr makes turn/steer fail;
// hang makes it never answer anything.
func codexAppServer(t *testing.T, status string, steerErr, hang bool) (string, *fakeCodexServer) {
	t.Helper()
	dir, err := os.MkdirTemp("", "cx") // short: a unix socket path is capped near 104 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "p.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeCodexServer{}
	up := websocket.Upgrader{}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.origin = f.origin || r.Header.Get("Origin") != ""
		f.mu.Unlock()
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			var m struct {
				ID     *int            `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if c.ReadJSON(&m) != nil {
				return
			}
			f.mu.Lock()
			f.methods = append(f.methods, m.Method)
			if m.Method == "turn/steer" {
				_ = json.Unmarshal(m.Params, &f.steer)
			}
			f.mu.Unlock()
			if hang || m.ID == nil {
				continue
			}
			// A notification before every answer: the client must skip it.
			_ = c.WriteJSON(map[string]any{"method": "thread/status/changed", "params": map[string]any{}})
			var res any = map[string]any{}
			switch m.Method {
			case "thread/turns/list":
				data := []any{}
				if status != "" {
					data = append(data, map[string]any{"id": "turn_9", "status": status, "items": []any{}})
				}
				res = map[string]any{"data": data, "nextCursor": nil}
			case "turn/steer":
				if steerErr {
					_ = c.WriteJSON(map[string]any{"id": *m.ID, "error": map[string]any{"code": -32600, "message": "no active turn"}})
					continue
				}
				res = map[string]any{"turnId": "turn_9"}
			}
			_ = c.WriteJSON(map[string]any{"id": *m.ID, "result": res})
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return sock, f
}

func TestCodexSteerSteersTheTurnInProgress(t *testing.T) {
	sock, f := codexAppServer(t, "inProgress", false, false)
	steered, err := SendCodexSteer(context.Background(), sock, "thr_1", "hello mid-turn")
	if err != nil || !steered {
		t.Fatalf("steered=%v err=%v", steered, err)
	}
	got := strings.Join(f.saw(), ",")
	if got != "initialize,initialized,thread/turns/list,turn/steer" {
		t.Fatalf("methods %s", got)
	}
	if f.steer["threadId"] != "thr_1" || f.steer["expectedTurnId"] != "turn_9" {
		t.Fatalf("steer params %v", f.steer)
	}
	in, _ := f.steer["input"].([]any)
	if len(in) != 1 || in[0].(map[string]any)["type"] != "text" || in[0].(map[string]any)["text"] != "hello mid-turn" {
		t.Fatalf("steer input %v", f.steer["input"])
	}
	if f.origin {
		t.Fatal("an Origin header was sent (app-server answers 403 to one)")
	}
}

func TestCodexSteerDoesNotSteerAnIdleThread(t *testing.T) {
	for _, status := range []string{"completed", "interrupted", "failed", ""} {
		sock, f := codexAppServer(t, status, false, false)
		steered, err := SendCodexSteer(context.Background(), sock, "thr_1", "x")
		if err != nil || steered {
			t.Fatalf("%q: steered=%v err=%v", status, steered, err)
		}
		for _, m := range f.saw() {
			if m == "turn/steer" {
				t.Fatalf("%q: steered an idle thread", status)
			}
		}
	}
}

func TestCodexSteerErrorIsNotSteered(t *testing.T) {
	sock, _ := codexAppServer(t, "inProgress", true, false)
	steered, err := SendCodexSteer(context.Background(), sock, "thr_1", "x")
	if steered || err == nil {
		t.Fatalf("steered=%v err=%v (want not steered, with the reason)", steered, err)
	}
}

func TestCodexSteerTimesOut(t *testing.T) {
	old := codexSteerTimeout
	codexSteerTimeout = 300 * time.Millisecond
	t.Cleanup(func() { codexSteerTimeout = old })
	sock, _ := codexAppServer(t, "inProgress", false, true)
	start := time.Now()
	steered, err := SendCodexSteer(context.Background(), sock, "thr_1", "x")
	if steered || err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("steered=%v err=%v after %v", steered, err, time.Since(start))
	}
}

func TestCodexSteerDeadSocketIsNotSteered(t *testing.T) {
	steered, err := SendCodexSteer(context.Background(), filepath.Join(t.TempDir(), "none.sock"), "thr_1", "x")
	if steered || err == nil {
		t.Fatalf("steered=%v err=%v", steered, err)
	}
}

func TestPlanCodexSteerNeedsTheDaemonsLiveServer(t *testing.T) {
	old := CodexAppServer
	t.Cleanup(func() { CodexAppServer = old })
	tgt := Target{PaneID: "p1", Program: "codex", PGID: 7, Meta: map[string]string{MetaCodexSession: "thr_1", MetaCodexAppServer: "/x/codex/p1.sock"}}
	isSock := func(string) bool { return false }

	// A stamp with no server the daemon adopted (a restored snapshot, a
	// restart): today's queue route, never the stamped socket.
	CodexAppServer = func(string) string { return "" }
	if r, err := Plan(tgt, isSock); err != nil || r.Adapter != RouteCodexQueue || r.Address != "thr_1" {
		t.Fatalf("no live server: %+v %v", r, err)
	}
	// The daemon adopted a different socket for this pane: the stamp loses.
	CodexAppServer = func(string) string { return "/other/codex/p1.sock" }
	if r, _ := Plan(tgt, isSock); r.Adapter != RouteCodexQueue {
		t.Fatalf("stamp differs from the adopted socket: %+v", r)
	}
	CodexAppServer = func(p string) string {
		if p == "p1" {
			return "/x/codex/p1.sock"
		}
		return ""
	}
	if r, err := Plan(tgt, isSock); err != nil || r.Adapter != RouteCodexSteer || r.Address != "/x/codex/p1.sock|thr_1" {
		t.Fatalf("live server: %+v %v", r, err)
	}
	// No thread id yet: nothing to steer or queue to (retried, as today).
	delete(tgt.Meta, MetaCodexSession)
	if _, err := Plan(tgt, isSock); err == nil {
		t.Fatal("no codex.session_id: want the retryable no-inbox error")
	}
}

func TestDispatchCodexSteerFallsBackToTheQueue(t *testing.T) {
	dir := t.TempDir()
	rec := filepath.Join(dir, "queued")
	bin := filepath.Join(dir, "codex")
	script := "#!/bin/sh\necho \"$@\" >> " + rec + "\necho 'Queued message 1 for thread thr_1'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RYSH_CODEX_BIN", bin)
	queued := func() int {
		b, _ := os.ReadFile(rec)
		return strings.Count(string(b), "queue --thread thr_1")
	}

	idle, _ := codexAppServer(t, "completed", false, false)
	if err := Dispatch(context.Background(), nil, Route{RouteCodexSteer, idle + "|thr_1"}, Target{PaneID: "p1"}, "next turn please"); err != nil {
		t.Fatalf("idle: %v", err)
	}
	if queued() != 1 {
		t.Fatalf("idle thread: queued %d times, want 1", queued())
	}
	bad, _ := codexAppServer(t, "inProgress", true, false)
	if err := Dispatch(context.Background(), nil, Route{RouteCodexSteer, bad + "|thr_1"}, Target{PaneID: "p1"}, "x"); err != nil {
		t.Fatalf("steer error: %v", err)
	}
	if queued() != 2 {
		t.Fatalf("steer error: queued %d times in all, want 2 (once per message)", queued())
	}
	live, f := codexAppServer(t, "inProgress", false, false)
	if err := Dispatch(context.Background(), nil, Route{RouteCodexSteer, live + "|thr_1"}, Target{PaneID: "p1"}, "x"); err != nil {
		t.Fatalf("live: %v", err)
	}
	if queued() != 2 || !strings.Contains(strings.Join(f.saw(), ","), "turn/steer") {
		t.Fatalf("live turn: queued %d (want still 2), methods %v", queued(), f.saw())
	}
}
