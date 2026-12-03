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
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/boatmove"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// FL-1 fleet move (rr-order-211; design root out/fl-1-design.md): every pane
// of a tab into ONE sandbox, against a FAKE v1 server with the real client.

const flSID2 = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"

type fakeFleetBoat struct {
	mu                  sync.Mutex
	failSeed, failStart int
	exited              string // layout key whose pane exits
	never               bool   // no pane ever runs
	created, deleted    int
	sshKeys             int // creates that asked for an ssh endpoint
	starts              int
	alwaysOn            []any
	llmFields           []string
	seedParts           []string
	seedIdems           []string
	startIdem           string
	startBody           map[string]any
	onStart             func() // runs at the fleet start (local agents working meanwhile)
}

func (f *fakeFleetBoat) server(t *testing.T) *httptest.Server {
	t.Helper()
	const id = "aaaa000000000002"
	base := "/api/v1/workspaces/ws1/sandboxes"
	var keys []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == base:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.created++
			f.alwaysOn = append(f.alwaysOn, body["always_on"])
			for k := range body {
				if strings.HasPrefix(k, "llm_") {
					f.llmFields = append(f.llmFields, k)
				}
			}
			// As the server: an ssh endpoint only for a create that asked for one.
			resp := map[string]any{"id": id, "state": "running", "units": 2}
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
			_ = json.NewEncoder(w).Encode(map[string]any{"files": 7, "bytes": 123})
		case r.Method == http.MethodPost && r.URL.Path == base+"/"+id+"/agents":
			f.starts++
			if f.onStart != nil {
				f.onStart()
			}
			f.startIdem = r.Header.Get("Idempotency-Key")
			_ = json.NewDecoder(r.Body).Decode(&f.startBody)
			if f.failStart != 0 {
				w.WriteHeader(f.failStart)
				_, _ = w.Write([]byte(`{"error":"no"}`))
				return
			}
			// One pane per layout pane: agents and shells.
			var panes []map[string]string
			keys = nil
			for _, p := range f.startBody["layout"].(map[string]any)["panes"].([]any) {
				k := p.(map[string]any)["key"].(string)
				keys = append(keys, k)
				panes = append(panes, map[string]string{"key": k, "pane": "rp-" + k, "state": "starting"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"panes": panes})
		case r.Method == http.MethodGet && r.URL.Path == base+"/"+id+"/panes":
			var panes []map[string]any
			for _, k := range keys {
				st := "running"
				switch {
				case f.never:
					st = "starting"
				case k == f.exited:
					st = "exited"
				}
				panes = append(panes, map[string]any{"id": "rp-" + k, "status": st})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"panes": panes})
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

func flGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	wintest.NeedTool(t, "git") // G10: the Windows host has no git; a stated skip, never a pass
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func flWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// flFleet: two claude panes in repo A (one in docs/), a shell in repo B.
func flFleet(t *testing.T, picks ...string) boatmove.Fleet {
	t.Helper()
	a, b := t.TempDir(), t.TempDir()
	for _, r := range []string{a, b} {
		flGit(t, r, "init", "-q")
	}
	flWrite(t, filepath.Join(a, "main.go"), "package main\n")
	flWrite(t, filepath.Join(a, "docs", "r.md"), "# r\n")
	flWrite(t, filepath.Join(b, "b.go"), "package b\n")
	projects := t.TempDir()
	flWrite(t, filepath.Join(projects, "p", bpSID+".jsonl"), "{}\n")
	flWrite(t, filepath.Join(projects, "p", flSID2+".jsonl"), "{}\n")
	f, err := boatmove.BuildFleet("work", []boatmove.FleetPaneIn{
		{Key: "aaaaaaa1", Kind: "claude", SessionID: bpSID, Cwd: a},
		{Key: "aaaaaaa2", Kind: "claude", SessionID: flSID2, Cwd: filepath.Join(a, "docs")},
		{Key: "aaaaaaa3", Kind: "shell", Cwd: b},
	}, picks, projects)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestBoatFleetMoveSucceeds(t *testing.T) {
	f := &fakeFleetBoat{}
	srv := f.server(t)
	res, err := boatFleetMove(context.Background(), bpClient(srv), flFleet(t, "aaaaaaa1"), true, 10*time.Millisecond, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if f.created != 1 || f.starts != 1 || f.deleted != 0 {
		t.Fatalf("created %d starts %d deleted %d: one sandbox, one batch start", f.created, f.starts, f.deleted)
	}
	// FL-2: always_on only when asked; LK: no model field.
	if len(f.alwaysOn) != 1 || f.alwaysOn[0] != true || len(f.llmFields) != 0 {
		t.Fatalf("always_on %v, model fields %v", f.alwaysOn, f.llmFields)
	}
	// boat-api (a): ONE seed, parts from 1, one Idempotency-Key.
	if len(f.seedParts) == 0 || f.seedParts[0] != "1" {
		t.Fatalf("seed parts %v", f.seedParts)
	}
	for _, k := range f.seedIdems {
		if k == "" || k != f.seedIdems[0] {
			t.Fatalf("seed parts must share one Idempotency-Key: %q", f.seedIdems)
		}
	}
	// boat-api (b): {layout, agents}, agents only for agent panes, one key.
	var ks []string
	for k := range f.startBody {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	if strings.Join(ks, ",") != "agents,layout" || !strings.HasSuffix(f.startIdem, "-fleet") || !strings.HasPrefix(f.startIdem, strings.TrimSuffix(f.seedIdems[0], "-seed")) {
		t.Fatalf("start body keys %v, idem %q (seed %q)", ks, f.startIdem, f.seedIdems[0])
	}
	ag := f.startBody["agents"].([]any)
	if len(ag) != 2 {
		t.Fatalf("agents %v: the shell pane is layout only", ag)
	}
	a0, a1 := ag[0].(map[string]any), ag[1].(map[string]any)
	if a0["resume"] == nil || a1["resume"] != nil {
		t.Fatalf("resume only for the picked pane: %v / %v", a0, a1)
	}
	if !strings.HasPrefix(a0["cwd"].(string), "/home/rysh/work/1-") || !strings.HasSuffix(a1["cwd"].(string), "/docs") {
		t.Fatalf("agent cwds %v %v", a0["cwd"], a1["cwd"])
	}
	want := map[string]string{"aaaaaaa1": "rp-aaaaaaa1", "aaaaaaa2": "rp-aaaaaaa2", "aaaaaaa3": "rp-aaaaaaa3"}
	if len(res.Panes) != 3 {
		t.Fatalf("panes %v", res.Panes)
	}
	for k, v := range want {
		if res.Panes[k] != v {
			t.Fatalf("panes %v, want %v", res.Panes, want)
		}
	}
	// NoSSH: no ssh endpoint asked for.
	if f.sshKeys != 0 {
		t.Fatalf("the create asked for an ssh endpoint %d time(s)", f.sshKeys)
	}
}

func TestBoatFleetMoveWithoutAlwaysOnSendsNone(t *testing.T) {
	f := &fakeFleetBoat{}
	srv := f.server(t)
	if _, err := boatFleetMove(context.Background(), bpClient(srv), flFleet(t), false, 10*time.Millisecond, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if len(f.alwaysOn) != 1 || f.alwaysOn[0] != nil {
		t.Fatalf("always_on %v: not asked, not sent", f.alwaysOn)
	}
}

// All or nothing: any failure deletes the sandbox and its local key, and no
// local pane is touched (boatFleetMove has no handle on one).
func TestBoatFleetMoveFailureCleansUp(t *testing.T) {
	for name, f := range map[string]*fakeFleetBoat{
		"seed refused":    {failSeed: http.StatusRequestEntityTooLarge},
		"start refused":   {failStart: http.StatusBadRequest},
		"one pane exited": {exited: "aaaaaaa2"},
		"never running":   {never: true},
	} {
		srv := f.server(t)
		_, err := boatFleetMove(context.Background(), bpClient(srv), flFleet(t, "all"), false, 10*time.Millisecond, 200*time.Millisecond)
		if err == nil {
			t.Errorf("%s: want an error", name)
			continue
		}
		if f.deleted != 1 {
			t.Errorf("%s: sandbox deleted %d times, want 1", name, f.deleted)
		}
	}
}

func TestBoatFleetInputs(t *testing.T) {
	repo := t.TempDir()
	tab := &domain.TabSnapshot{ID: "t1", Title: "work", Lanes: []domain.LaneSnapshot{
		{ID: "l1", Name: "lead", PaneGroups: []domain.PaneGroupSnapshot{{Panes: []domain.PaneSnapshot{
			{ID: "aaaaaaa1-0000-4000-8000-000000000001", Title: "mgr", Meta: map[string]string{
				metaAgentKind: "claude", metaClaudeSessionID: bpSID, metaAgentCwd: repo, "fleet.role": "manager", "fleet.comm": "x"}},
		}}}},
		{ID: "l2", PaneGroups: []domain.PaneGroupSnapshot{{Panes: []domain.PaneSnapshot{
			{ID: "aaaaaaa3-0000-4000-8000-000000000003", Title: "sh", ShellCwd: repo},
		}}}},
	}}
	in, err := boatFleetInputs(tab)
	if err != nil {
		t.Fatal(err)
	}
	if len(in) != 2 {
		t.Fatalf("inputs %+v", in)
	}
	if in[0].Key != "aaaaaaa1" || in[0].Kind != "claude" || in[0].SessionID != bpSID || in[0].Cwd != repo || in[0].Lane != "lead" || in[0].Fleet["fleet.role"] != "manager" {
		t.Fatalf("agent input %+v", in[0])
	}
	if in[1].Key != "aaaaaaa3" || in[1].Kind != "shell" || in[1].Cwd != repo || in[1].Lane != "l2" {
		t.Fatalf("shell input %+v", in[1])
	}
	// A pane already in Boat cannot move again; a stub tab is not a tab.
	tab.Lanes[1].PaneGroups[0].Panes[0].Meta = map[string]string{boatMetaSandbox: "aaaa000000000001"}
	if _, err := boatFleetInputs(tab); err == nil || !strings.Contains(err.Error(), "aaaaaaa3") {
		t.Fatalf("a pane already in Boat: %v", err)
	}
	if _, err := boatFleetInputs(&domain.TabSnapshot{ID: "t1", Partial: true}); err == nil {
		t.Fatal("a partial tab snapshot was taken as a tab")
	}
}

func TestParseBoatFleet(t *testing.T) {
	o, err := parseBoatFleet([]string{"--fleet", "work", "--with-transcript=aaaaaaa1,aaaaaaa2", "--always-on", "--yes=abc123"})
	if err != nil {
		t.Fatal(err)
	}
	if o.tab != "work" || o.yes != "abc123" || !o.alwaysOn || strings.Join(o.picks, ",") != "aaaaaaa1,aaaaaaa2" {
		t.Fatalf("%+v", o)
	}
	o, err = parseBoatFleet([]string{"--fleet=2", "--with-transcript=all"})
	if err != nil || o.tab != "2" || strings.Join(o.picks, ",") != "all" || o.yes != "" || o.alwaysOn {
		t.Fatalf("%+v %v", o, err)
	}
	for _, bad := range [][]string{
		{"--fleet", "work", "--with-transcript"}, // name the panes or all
		{"--fleet", "work", "--nope"},
		{"--fleet"},
		{"--fleet", "work", "extra"},
	} {
		if _, err := parseBoatFleet(bad); err == nil {
			t.Errorf("%v: accepted", bad)
		}
	}
}

// As for one pane: a fleet whose files or picked transcripts move on during
// the move is not handed over.
func TestBoatFleetMoveRefusesToForkWhatMovedOn(t *testing.T) {
	fl := flFleet(t, "aaaaaaa1")
	f := &fakeFleetBoat{}
	f.onStart = func() { flWrite(t, filepath.Join(fl.Roots[0].Dir, "main.go"), "package main\n\nfunc main() {}\n") }
	srv := f.server(t)
	_, err := boatFleetMove(context.Background(), bpClient(srv), fl, false, 10*time.Millisecond, 2*time.Second)
	if err == nil || !strings.Contains(err.Error(), "kept working") || f.deleted != 1 {
		t.Fatalf("a fleet that moved on during the move: %v, deleted %d (want refused and the sandbox deleted)", err, f.deleted)
	}
}
