// SPDX-License-Identifier: Apache-2.0

package daemontest_test

import (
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

	"github.com/rysh-ai/rysh-cli-code/internal/daemontest"
)

// BP pane state end to end (cli-core asked for it): an agent pane is moved to
// a FAKE v1 sandbox server; the pane keeps its place with the link to its run;
// after `rysh restart` the agent is NOT started again locally (it runs in
// Boat on the same session). Boat is NoSSH (competitor-boat product call
// 11-20, security-lead ledger 401): the create asks for no ssh endpoint and no
// remote tab is added, before or after the restart.
// No model key is needed or sent (security-lead ledger 394, option b: a Boat
// v1 create takes none), so the move works with an empty ##secret store.

const (
	bpE2ESandbox = "aaaa000000000001"
	bpE2EPane    = "11111111-2222-4333-8444-555555555555"
	bpE2ESID     = "0f8b7c1e-2a3d-4e5f-8a9b-0c1d2e3f4a5b"
	bpE2EHostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"
)

type bpFakeBoat struct {
	mu                    sync.Mutex
	created, agents, gets int
	llmFields             []string // llm_* fields of create bodies
	sshKeys               int      // creates that asked for an ssh endpoint
}

func (f *bpFakeBoat) server(t *testing.T) *httptest.Server {
	t.Helper()
	base := "/api/v1/workspaces/ws1/sandboxes"
	// As the server for a NoSSH create: no ssh endpoint.
	run := map[string]any{"id": bpE2ESandbox, "state": "running", "units": 1}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == base:
			f.created++
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			for k := range body {
				if strings.HasPrefix(k, "llm_") {
					f.llmFields = append(f.llmFields, k)
				}
			}
			if _, ok := body["ssh_public_key"]; ok {
				f.sshKeys++
			}
			_ = json.NewEncoder(w).Encode(run)
		case r.Method == http.MethodGet && r.URL.Path == base+"/"+bpE2ESandbox:
			f.gets++
			_ = json.NewEncoder(w).Encode(run)
		case r.Method == http.MethodPut && r.URL.Path == base+"/"+bpE2ESandbox+"/seed":
			_, _ = io.Copy(io.Discard, r.Body)
			_ = json.NewEncoder(w).Encode(map[string]any{"files": 1, "bytes": 13})
		case r.Method == http.MethodPost && r.URL.Path == base+"/"+bpE2ESandbox+"/agents":
			f.agents++
			_, _ = io.Copy(io.Discard, r.Body)
			_ = json.NewEncoder(w).Encode(map[string]any{"pane": bpE2EPane, "state": "starting"})
		case r.Method == http.MethodGet && r.URL.Path == base+"/"+bpE2ESandbox+"/panes":
			_ = json.NewEncoder(w).Encode(map[string]any{"panes": []map[string]any{{"id": bpE2EPane, "status": "running"}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestBPMovedPaneStaysInBoatAcrossARestart(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	fake := &bpFakeBoat{}
	srv := fake.server(t)

	// Everything the daemon reads or writes for the move stays in temp dirs:
	// the claude transcript store and the hosted key store.
	claudeDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	t.Setenv("RYSH_HOSTED_DIR", t.TempDir())
	repo := t.TempDir()
	git := exec.Command("git", "init", "-q")
	git.Dir = repo
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	_ = os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\n"), 0o644)
	// claude files a session under projects/<cwd with / and . as ->/.
	key := strings.NewReplacer("/", "-", ".", "-").Replace(repo)
	_ = os.MkdirAll(filepath.Join(claudeDir, "projects", key), 0o755)
	_ = os.WriteFile(filepath.Join(claudeDir, "projects", key, bpE2ESID+".jsonl"), []byte("{}\n"), 0o600)

	s := daemontest.FreshWithConfig(t, "upstream:\n  url: "+srv.URL+"\n  api_key: fake-api-key-for-tests\n  workspace: ws1\n")
	pane := paneIDs(t, s)[0]
	for _, kv := range [][2]string{{"agent.native", "claude"}, {"agent.kind", "claude"}, {"agent.cwd", repo}, {"claude.session_id", bpE2ESID}} {
		s.MustSucceed(t, "##pane meta --pane "+pane+" set "+kv[0]+" "+kv[1])
	}
	spWaitFor(t, s, "##pane meta --pane "+pane+" list", func(o string) bool { return strings.Contains(o, bpE2ESID) })

	// The move: the sandbox's agent runs, the pane records the link; no ssh,
	// no remote tab.
	// Preview first (nothing leaves); the move takes the preview's plan digest.
	preview := s.MustSucceed(t, "##boat move "+pane)
	i := strings.Index(preview, "--yes=")
	if i < 0 {
		t.Fatalf("no plan in the preview:\n%s", preview)
	}
	digest := strings.Fields(preview[i+len("--yes="):])[0]
	if strings.Contains(preview, "##secret") {
		t.Errorf("the preview still asks for a model key in ##secret:\n%s", preview)
	}
	s.MustSucceed(t, "##boat move "+pane+" --with-transcript --yes="+digest)
	spWaitFor(t, s, "##pane meta --pane "+pane+" list", func(o string) bool {
		return strings.Contains(o, "boat.sandbox") && strings.Contains(o, bpE2ESandbox) && strings.Contains(o, bpE2EPane)
	})
	fake.mu.Lock()
	llm, sshKeys := fake.llmFields, fake.sshKeys
	fake.mu.Unlock()
	if len(llm) != 0 {
		t.Fatalf("the create body carried model fields %v; a Boat create takes no model key", llm)
	}
	if sshKeys != 0 {
		t.Fatalf("the create asked for an ssh endpoint %d time(s); Boat is NoSSH", sshKeys)
	}
	if out := s.MustSucceed(t, "##remote list"); strings.Contains(out, "hosted-"+bpE2ESandbox) {
		t.Fatalf("the move added a remote tab; Boat is NoSSH:\n%s", out)
	}

	// A restart: the link survives, the agent is not resumed locally, and no
	// remote tab appears (NoSSH: the restart sweep has nothing to re-attach).
	spRestart(t, s)
	spWaitFor(t, s, "##pane meta --pane "+pane+" list", func(o string) bool {
		return strings.Contains(o, "boat.sandbox") && strings.Contains(o, bpE2ESandbox)
	})
	if out, _ := s.CLI(t, "screen", "--session", s.Name, "--pane-id", pane); strings.Contains(out, "--resume") {
		t.Errorf("the restart resumed the moved agent locally (two agents on one session):\n%s", out)
	}
	if out := s.MustSucceed(t, "##remote list"); strings.Contains(out, "hosted-"+bpE2ESandbox) {
		t.Errorf("a remote tab came back after the restart; Boat is NoSSH:\n%s", out)
	}
}
