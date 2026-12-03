// SPDX-License-Identifier: Apache-2.0

package hosted

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
)

// FL-1 fleet move: the batch agent start agreed with boat-api (rule 0k picks
// a-c; design root out/fl-1-design.md).

func fleetStart() FleetStart {
	return FleetStart{
		Layout: json.RawMessage(`{"tab":"work","panes":[]}`),
		Agents: []FleetAgentStart{
			{Key: "p1", Kind: "claude", Cwd: "/home/rysh/work/1-a", Resume: &AgentResume{SessionID: "0f8b7c1e-2a3d-4e5f-8a9b-0c1d2e3f4a5b", Transcript: ".rysh-move/0f8b7c1e-2a3d-4e5f-8a9b-0c1d2e3f4a5b.jsonl"}},
			{Key: "p2", Kind: "claude", Cwd: "/home/rysh/work/1-a/docs"},
		},
	}
}

func keysOf(m map[string]any) string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return strings.Join(ks, ",")
}

func TestSandboxStartFleet(t *testing.T) {
	var method, gotPath, gotIdem string
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, gotPath, gotIdem = r.Method, r.URL.Path, r.Header.Get("Idempotency-Key")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		_ = json.NewEncoder(w).Encode(map[string]any{"panes": []map[string]string{
			{"key": "p1", "pane": "rp1", "state": "starting"},
			{"key": "p2", "pane": "rp2", "state": "starting"},
		}})
	}))
	defer srv.Close()
	c := &Client{Conn: Conn{URL: srv.URL, APIKey: "k", WorkspaceID: "ws1"}}
	res, err := c.SandboxStartFleet(context.Background(), "aaaa000000000001", fleetStart(), "move-abc")
	if err != nil {
		t.Fatal(err)
	}
	if method != http.MethodPost || gotPath != "/api/v1/workspaces/ws1/sandboxes/aaaa000000000001/agents" {
		t.Fatalf("%s %s", method, gotPath)
	}
	// One key for the whole batch.
	if gotIdem != "move-abc-fleet" {
		t.Fatalf("idem %q", gotIdem)
	}
	if k := keysOf(got); k != "agents,layout" {
		t.Fatalf("body keys %s (the server refuses unknown fields)", k)
	}
	if l := got["layout"].(map[string]any); l["tab"] != "work" {
		t.Fatalf("layout sent as %v, want the doc itself", got["layout"])
	}
	ag := got["agents"].([]any)
	a0, a1 := ag[0].(map[string]any), ag[1].(map[string]any)
	if keysOf(a0) != "cwd,key,kind,resume" || keysOf(a1) != "cwd,key,kind" {
		t.Fatalf("agent keys %s / %s", keysOf(a0), keysOf(a1))
	}
	if len(res.Panes) != 2 || res.Panes[0].Key != "p1" || res.Panes[0].Pane != "rp1" {
		t.Fatalf("result %+v", res)
	}
}

func TestSandboxStartFleetRefusesBeforeAnyRequest(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits++ }))
	defer srv.Close()
	c := &Client{Conn: Conn{URL: srv.URL, APIKey: "k", WorkspaceID: "ws1"}}
	cases := map[string]func(*FleetStart){
		"no agents": func(f *FleetStart) { f.Agents = nil },
		"over the cap": func(f *FleetStart) {
			a := f.Agents[1]
			for len(f.Agents) <= MaxFleetAgents {
				f.Agents = append(f.Agents, a)
			}
		},
		"key twice":    func(f *FleetStart) { f.Agents[1].Key = "p1" },
		"bad key":      func(f *FleetStart) { f.Agents[1].Key = "p 2;x" },
		"shell agent":  func(f *FleetStart) { f.Agents[1].Kind = "shell" },
		"relative cwd": func(f *FleetStart) { f.Agents[1].Cwd = "work/1-a" },
		"cwd escapes":  func(f *FleetStart) { f.Agents[1].Cwd = "/home/rysh/work/../x" },
		"bad resume":   func(f *FleetStart) { f.Agents[0].Resume.Transcript = "/etc/passwd" },
		// boat-api: the server reads a transcript only under .rysh-move/.
		"transcript outside .rysh-move": func(f *FleetStart) { f.Agents[0].Resume.Transcript = "1-a/session.jsonl" },
		"no layout":                     func(f *FleetStart) { f.Layout = nil },
		"layout not json":               func(f *FleetStart) { f.Layout = json.RawMessage(`{"tab":`) },
		"layout over 16 KiB": func(f *FleetStart) {
			f.Layout = json.RawMessage(`{"tab":"` + strings.Repeat("x", MaxFleetLayout) + `"}`)
		},
	}
	for name, mut := range cases {
		f := fleetStart()
		mut(&f)
		if _, err := c.SandboxStartFleet(context.Background(), "aaaa000000000001", f, "move-abc"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if hits != 0 {
		t.Fatalf("%d requests reached the server", hits)
	}
}

// FL-2: always_on is sent only when asked for (the server refuses it past
// RYSH_SANDBOXES_ALWAYS_ON_MAX; ledger 426 A-1).
func TestSandboxCreateAlwaysOn(t *testing.T) {
	for _, on := range []bool{false, true} {
		var got map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &got)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "aaaa000000000001", "state": "running"})
		}))
		c := &Client{Conn: Conn{URL: srv.URL, APIKey: "k", WorkspaceID: "ws1"}}
		_, err := c.SandboxCreate(context.Background(), SandboxCreateOptions{SSHPublicKey: "ssh-ed25519 AAAA", AlwaysOn: on})
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		if v, ok := got["always_on"]; ok != on || (on && v != true) {
			t.Fatalf("always_on=%v: body %v", on, got)
		}
	}
}
