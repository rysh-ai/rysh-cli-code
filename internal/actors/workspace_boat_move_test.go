// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/boatmove"
	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// BP "Run this pane in Boat": the move against a FAKE v1 sandbox server
// (contract root out/cli-core-bp-contract.md v2), with the real client.

const bpSID = "0f8b7c1e-2a3d-4e5f-8a9b-0c1d2e3f4a5b"
const bpHostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"

type fakeBoat struct {
	mu                       sync.Mutex
	failSeed, failAgent      int // HTTP status to answer, 0 = ok
	paneStatus               string
	sandboxState             string // GET /sandboxes/{id} state; "" = running
	created, deleted, agents int
	sshKeys                  int // creates that asked for an ssh endpoint
	installing               int // agent starts answered 503 agent_installing first
	installFailed            bool
	agentExited              bool   // agent start answers 502 agent_exited (boat-api AX-1)
	onAgents                 func() // runs at each agent start (a local agent working meanwhile)
	agentIdems               []string
	seedParts                []string
	seedIdems                []string
	llmFields                []string // llm_* fields of the create body
	agentBody                map[string]any
}

func (f *fakeBoat) server(t *testing.T) *httptest.Server {
	t.Helper()
	const id = "aaaa000000000001"
	base := "/api/v1/workspaces/ws1/sandboxes"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == base:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.created++
			for k := range body {
				if strings.HasPrefix(k, "llm_") {
					f.llmFields = append(f.llmFields, k)
				}
			}
			// As the server: an ssh endpoint only for a create that asked for one.
			resp := map[string]any{"id": id, "state": "running", "units": 1}
			if _, ok := body["ssh_public_key"]; ok {
				f.sshKeys++
				resp["ssh"] = map[string]any{"host": "127.0.0.1", "port": 2222, "user": "rysh", "host_key": bpHostKey}
			}
			_ = json.NewEncoder(w).Encode(resp)
		case r.Method == http.MethodPut && r.URL.Path == base+"/"+id+"/seed":
			if f.failSeed != 0 {
				w.WriteHeader(f.failSeed)
				_, _ = w.Write([]byte(`{"error":"too big"}`))
				return
			}
			_, _ = io.Copy(io.Discard, r.Body)
			f.seedParts = append(f.seedParts, r.URL.Query().Get("part"))
			f.seedIdems = append(f.seedIdems, r.Header.Get("Idempotency-Key"))
			_ = json.NewEncoder(w).Encode(map[string]any{"files": 5, "bytes": 99})
		case r.Method == http.MethodPost && r.URL.Path == base+"/"+id+"/agents":
			f.agents++
			if f.onAgents != nil {
				f.onAgents()
			}
			f.agentIdems = append(f.agentIdems, r.Header.Get("Idempotency-Key"))
			_ = json.NewDecoder(r.Body).Decode(&f.agentBody)
			if f.agentExited {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`{"error":"the agent exited right after it started","code":"agent_exited"}`))
				return
			}
			if f.installFailed {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":"the agent's first-boot install failed in this sandbox; create a new sandbox","code":"agent_install_failed"}`))
				return
			}
			if f.installing > 0 {
				f.installing--
				w.Header().Set("Retry-After", "30")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":"the agent is still being installed in this sandbox (a first-boot install, minutes after create); try again shortly","code":"agent_installing"}`))
				return
			}
			if f.failAgent != 0 {
				w.WriteHeader(f.failAgent)
				_, _ = w.Write([]byte(`{"error":"no"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"pane": "11111111-2222-4333-8444-555555555555", "state": "starting"})
		case r.Method == http.MethodGet && r.URL.Path == base+"/"+id:
			state := f.sandboxState
			if state == "" {
				state = "running"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "state": state, "units": 2})
		case r.Method == http.MethodGet && r.URL.Path == base+"/"+id+"/panes":
			_ = json.NewEncoder(w).Encode(map[string]any{"panes": []map[string]any{{"id": "11111111-2222-4333-8444-555555555555", "status": f.paneStatus}}})
		case r.Method == http.MethodDelete && r.URL.Path == base+"/"+id:
			f.deleted++
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "state": "deleted"})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func bpPlan(t *testing.T) boatmove.Plan {
	t.Helper()
	repo := t.TempDir()
	wintest.NeedTool(t, "git") // G10: the Windows host has no git; a stated skip, never a pass
	for _, args := range [][]string{{"init", "-q"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	projects := t.TempDir()
	if err := os.MkdirAll(filepath.Join(projects, "p"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projects, "p", bpSID+".jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := boatmove.Build(repo, "claude", bpSID, projects)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func bpClient(srv *httptest.Server) *hosted.Client {
	return &hosted.Client{Conn: hosted.Conn{URL: srv.URL, APIKey: "k", WorkspaceID: "ws1"}}
}

func TestBoatMoveSucceeds(t *testing.T) {
	f := &fakeBoat{paneStatus: "running"}
	srv := f.server(t)
	res, err := boatMove(context.Background(), bpClient(srv), bpPlan(t), 10*time.Millisecond, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if res.RemotePane != "11111111-2222-4333-8444-555555555555" || res.Sandbox.ID == "" || f.deleted != 0 {
		t.Fatalf("res %+v deleted %d", res, f.deleted)
	}
	// boat-api's contract (3b29520d): parts are numbered from 1 and every part
	// of one seed carries the SAME Idempotency-Key.
	// LK (security-lead ledger 394, option b): no model key or model field
	// goes in the create body.
	if len(f.seedParts) == 0 || f.seedParts[0] != "1" || len(f.llmFields) != 0 {
		t.Fatalf("seed parts %v, model fields in the create body %v", f.seedParts, f.llmFields)
	}
	for _, k := range f.seedIdems {
		if k == "" || k != f.seedIdems[0] {
			t.Fatalf("seed parts must share one Idempotency-Key: %q", f.seedIdems)
		}
	}
	r, _ := f.agentBody["resume"].(map[string]any)
	if f.agentBody["kind"] != "claude" || f.agentBody["cwd"] != "/home/rysh/work" || r["session_id"] != bpSID || r["transcript"] != boatmove.TranscriptInSeed(bpSID) {
		t.Fatalf("agent body %v", f.agentBody)
	}
	// NoSSH (competitor-boat product call 11-20, security-lead ledger 401):
	// the create asks for no ssh endpoint (and boatMove has no key store).
	if f.sshKeys != 0 {
		t.Fatalf("the create asked for an ssh endpoint %d time(s)", f.sshKeys)
	}
}

// Any failure before the hand-over deletes the sandbox;
// the caller's local agent was never touched (boatMove has no handle on it).
func TestBoatMoveFailureCleansUp(t *testing.T) {
	for name, f := range map[string]*fakeBoat{
		"seed refused":  {failSeed: http.StatusRequestEntityTooLarge, paneStatus: "running"},
		"agent refused": {failAgent: http.StatusConflict, paneStatus: "running"},
		"agent exited":  {paneStatus: "exited"},
		"never running": {paneStatus: "starting"},
	} {
		srv := f.server(t)
		_, err := boatMove(context.Background(), bpClient(srv), bpPlan(t), 10*time.Millisecond, 200*time.Millisecond)
		if err == nil {
			t.Errorf("%s: want an error", name)
			continue
		}
		if f.deleted != 1 {
			t.Errorf("%s: sandbox deleted %d times, want 1", name, f.deleted)
		}
		if strings.Contains(err.Error(), "sk-fake-key") {
			t.Errorf("%s: the model key leaked into the error", name)
		}
	}
}

// ##boat attach <sandbox> under NoSSH (competitor-boat product call 11-20):
// a Boat run has no ssh endpoint, so there is no remote tab and no local key;
// the check asks the v1 sandbox (SandboxGet) that it runs, and the run is
// reached through the API.
func TestBoatRunCheck(t *testing.T) {
	f := &fakeBoat{paneStatus: "running"}
	srv := f.server(t)
	const id = "aaaa000000000001"
	if err := boatRunCheck(context.Background(), bpClient(srv), id); err != nil {
		t.Fatalf("a running sandbox must pass: %v", err)
	}
	f.mu.Lock()
	f.sandboxState = "stopped"
	f.mu.Unlock()
	if err := boatRunCheck(context.Background(), bpClient(srv), id); err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Fatalf("a stopped sandbox must be refused naming its state: %v", err)
	}
	if err := boatRunCheck(context.Background(), bpClient(srv), "x; rm -rf ~"); err == nil {
		t.Fatal("an invalid sandbox id must be refused")
	}
}

// The hand-over and ##boat attach say how to reach a moved agent: the API
// commands, never ssh (no 'SSH into your sandbox' wording, claims).
func TestBoatReachRowsNameTheAPINotSSH(t *testing.T) {
	const id, pane = "aaaa000000000001", "11111111-2222-4333-8444-555555555555"
	rows := strings.Join(boatReachRows(id, pane), "\n")
	for _, want := range []string{"rysh sandbox prompt " + id + " --pane " + pane, "rysh sandbox events " + id, "rysh sandbox exec " + id} {
		if !strings.Contains(rows, want) {
			t.Errorf("reach rows lack %q:\n%s", want, rows)
		}
	}
	if strings.Contains(strings.ToLower(rows), "ssh") {
		t.Errorf("reach rows mention ssh:\n%s", rows)
	}
}

// boat-api 54761570: while claude's first-boot install runs in a new sandbox
// (minutes; 837 s seen), the agent start answers 503 agent_installing with
// Retry-After. The move waits it out with the same Idempotency-Key, inside
// its own deadline; a failed install (409) says so and undoes the move.
func TestBoatMoveWaitsForTheAgentInstall(t *testing.T) {
	f := &fakeBoat{paneStatus: "running", installing: 5}
	srv := f.server(t)
	c := bpClient(srv)
	c.Retry = boatInstallRetry
	waits := 0
	c.Retry.Sleep = func(context.Context, time.Duration) error { waits++; return nil }
	if _, err := boatMove(context.Background(), c, bpPlan(t), 10*time.Millisecond, 2*time.Second); err != nil {
		t.Fatalf("a move must wait out the install: %v", err)
	}
	if f.agents != 6 || waits != 5 || f.deleted != 0 {
		t.Fatalf("agent starts %d (want 6), waits %d (want 5), deleted %d", f.agents, waits, f.deleted)
	}
	for _, k := range f.agentIdems {
		if k == "" || k != f.agentIdems[0] {
			t.Fatalf("every retry carries the same Idempotency-Key: %q", f.agentIdems)
		}
	}
	// 30 s a wait: the budget covers a 30 min install.
	if boatInstallRetry.Max < 60 {
		t.Fatalf("boatInstallRetry.Max %d is under 60 (30 min at Retry-After 30)", boatInstallRetry.Max)
	}
	failed := &fakeBoat{paneStatus: "running", installFailed: true}
	srv = failed.server(t)
	_, err := boatMove(context.Background(), bpClient(srv), bpPlan(t), 10*time.Millisecond, 2*time.Second)
	if err == nil || !strings.Contains(err.Error(), "install") || failed.deleted != 1 {
		t.Fatalf("a failed install: %v, deleted %d (want it named and the sandbox deleted)", err, failed.deleted)
	}
}

// The local agent keeps running until the sandbox's agent is up. If it works
// on meanwhile (its transcript or a file moves on), the sandbox would resume
// an older session and the two would fork: the move fails, the sandbox goes,
// the local agent keeps everything (FL-1 dev e2e 11-20: 50 local turns after
// the seed were not in the sandbox).
func TestBoatMoveRefusesToForkASessionThatMovedOn(t *testing.T) {
	plan := bpPlan(t)
	f := &fakeBoat{paneStatus: "running", onAgents: func() {
		fh, err := os.OpenFile(plan.Transcript, os.O_APPEND|os.O_WRONLY, 0)
		if err == nil {
			_, _ = fh.WriteString(`{"type":"assistant"}` + "\n")
			_ = fh.Close()
		}
	}}
	srv := f.server(t)
	_, err := boatMove(context.Background(), bpClient(srv), plan, 10*time.Millisecond, 2*time.Second)
	if err == nil || !strings.Contains(err.Error(), "kept working") || f.deleted != 1 {
		t.Fatalf("a session that moved on during the move: %v, deleted %d (want refused and the sandbox deleted)", err, f.deleted)
	}
}

// boat-api AX-1 (rysh-server 1a05fe70): the agent start answers 502
// agent_exited when the agent exits at once or does not come up in 30 s. The
// move says so in its own words, does not retry, deletes the sandbox and
// never touches the local agent.
func TestBoatMoveNamesAnAgentThatExitedAtStart(t *testing.T) {
	f := &fakeBoat{paneStatus: "running", agentExited: true}
	srv := f.server(t)
	_, err := boatMove(context.Background(), bpClient(srv), bpPlan(t), 10*time.Millisecond, 2*time.Second)
	if err == nil || !strings.Contains(err.Error(), "exited in the sandbox right after it started") {
		t.Fatalf("502 agent_exited: %v (want the fixed sentence)", err)
	}
	if f.agents != 1 || f.deleted != 1 {
		t.Fatalf("agent starts %d (want 1, no retry), deleted %d (want 1)", f.agents, f.deleted)
	}
}
