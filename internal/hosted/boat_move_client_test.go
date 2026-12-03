// SPDX-License-Identifier: Apache-2.0

package hosted

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// BP "Run this pane in Boat" — the client half of the contract agreed with
// boat-api (root out/cli-core-bp-contract.md v2).

func TestSandboxSeedPart(t *testing.T) {
	var gotPath, gotQuery, gotIdem, gotType, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		gotIdem, gotType = r.Header.Get("Idempotency-Key"), r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		_ = json.NewEncoder(w).Encode(map[string]any{"files": 3, "bytes": 42})
	}))
	defer srv.Close()
	c := &Client{Conn: Conn{URL: srv.URL, APIKey: "k", WorkspaceID: "ws1"}}
	res, err := c.SandboxSeed(context.Background(), "aaaa000000000001", 2, "move-abc", strings.NewReader("TARGZ"))
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/api/v1/workspaces/ws1/sandboxes/aaaa000000000001/seed" || gotQuery != "part=2" {
		t.Fatalf("path %q query %q", gotPath, gotQuery)
	}
	// One key for every part of a seed (boat-api 3b29520d): a new key on a
	// seeded sandbox is 409 seed_conflict.
	if gotIdem != "move-abc-seed" || gotType != "application/gzip" || gotBody != "TARGZ" {
		t.Fatalf("idem %q type %q body %q", gotIdem, gotType, gotBody)
	}
	if res.Files != 3 || res.Bytes != 42 {
		t.Fatalf("result %+v", res)
	}
}

func TestSandboxSeedRefusals(t *testing.T) {
	for _, status := range []int{http.StatusRequestEntityTooLarge, http.StatusConflict} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":"no"}`))
		}))
		c := &Client{Conn: Conn{URL: srv.URL, APIKey: "k", WorkspaceID: "ws1"}}
		_, err := c.SandboxSeed(context.Background(), "aaaa000000000001", 0, "move-abc", strings.NewReader("x"))
		srv.Close()
		if err == nil {
			t.Fatalf("status %d: want an error", status)
		}
	}
}

func TestSandboxStartAgent(t *testing.T) {
	var got map[string]any
	var gotIdem string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/workspaces/ws1/sandboxes/aaaa000000000001/agents" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		gotIdem = r.Header.Get("Idempotency-Key")
		_ = json.NewDecoder(r.Body).Decode(&got)
		_ = json.NewEncoder(w).Encode(map[string]any{"pane": "p-remote", "state": "starting"})
	}))
	defer srv.Close()
	c := &Client{Conn: Conn{URL: srv.URL, APIKey: "k", WorkspaceID: "ws1"}}
	a := AgentStart{Kind: "claude", Cwd: "/home/rysh/work", Resume: &AgentResume{SessionID: "0f8b7c1e-2a3d-4e5f-8a9b-0c1d2e3f4a5b", Transcript: "session.jsonl"}}
	res, err := c.SandboxStartAgent(context.Background(), "aaaa000000000001", a, "move-abc")
	if err != nil {
		t.Fatal(err)
	}
	if res.Pane != "p-remote" || res.State != "starting" || gotIdem != "move-abc-agent" {
		t.Fatalf("res %+v idem %q", res, gotIdem)
	}
	if _, has := got["args"]; has {
		t.Fatal("no free args may be sent (contract v2 B)")
	}
	r, _ := got["resume"].(map[string]any)
	if got["kind"] != "claude" || r["session_id"] != a.Resume.SessionID || r["transcript"] != "session.jsonl" {
		t.Fatalf("body %v", got)
	}
}

// The client refuses what the server would refuse, before any request.
func TestSandboxStartAgentValidates(t *testing.T) {
	c := &Client{Conn: Conn{URL: "https://rysh.example", APIKey: "k", WorkspaceID: "ws1"}}
	sid := "0f8b7c1e-2a3d-4e5f-8a9b-0c1d2e3f4a5b"
	for _, a := range []AgentStart{
		{Kind: "bash", Cwd: "/home/rysh/work"},
		{Kind: "claude", Cwd: "relative"},
		{Kind: "claude", Cwd: "/home/rysh/work", Resume: &AgentResume{SessionID: "x; rm -rf ~", Transcript: "s.jsonl"}},
		{Kind: "claude", Cwd: "/home/rysh/work", Resume: &AgentResume{SessionID: sid, Transcript: "../s.jsonl"}},
		{Kind: "claude", Cwd: "/home/rysh/work", Resume: &AgentResume{SessionID: sid, Transcript: "/abs/s.jsonl"}},
		{Kind: "claude", Cwd: "/home/rysh/work", Resume: &AgentResume{SessionID: sid, Transcript: "s.txt"}},
	} {
		if _, err := c.SandboxStartAgent(context.Background(), "aaaa000000000001", a, "k1"); err == nil {
			t.Errorf("%+v: want a refusal before any request", a)
		}
	}
}

func TestSandboxRateFields(t *testing.T) {
	var s Sandbox
	if err := json.Unmarshal([]byte(`{"id":"a","units":2,"price_per_hour":{"amount_minor":12,"currency":"usd"}}`), &s); err != nil {
		t.Fatal(err)
	}
	if s.Units != 2 || s.PricePerHour == nil || s.PricePerHour.AmountMinor != 12 || s.PricePerHour.Currency != "usd" {
		t.Fatalf("%+v", s)
	}
	var off Sandbox
	if err := json.Unmarshal([]byte(`{"id":"a","units":1}`), &off); err != nil || off.PricePerHour != nil {
		t.Fatalf("no price while billing is off: %+v %v", off.PricePerHour, err)
	}
}

// Parts are 1..64 (boat-api 3b29520d); anything else is refused before any
// request is sent.
func TestSandboxSeedPartRange(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_ = json.NewEncoder(w).Encode(map[string]any{"files": 1, "bytes": 1})
	}))
	defer srv.Close()
	c := &Client{Conn: Conn{URL: srv.URL, APIKey: "k", WorkspaceID: "ws1"}}
	for _, part := range []int{-1, 0, 65} {
		if _, err := c.SandboxSeed(context.Background(), "aaaa000000000001", part, "move-abc", strings.NewReader("x")); err == nil {
			t.Errorf("part %d was accepted", part)
		}
	}
	if calls != 0 {
		t.Fatalf("%d request(s) sent for out-of-range parts", calls)
	}
	for _, part := range []int{1, 64} {
		if _, err := c.SandboxSeed(context.Background(), "aaaa000000000001", part, "move-abc", strings.NewReader("x")); err != nil {
			t.Errorf("part %d: %v", part, err)
		}
	}
}
