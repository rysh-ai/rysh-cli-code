// SPDX-License-Identifier: Apache-2.0

package daemontest_test

// RED 9 and 16 for `rysh eval compare` (design 127, EVAL-CMP; security-lead
// 15409 R6, 15412 MED-1). Both drive the built binary end to end: the baseline
// is recorded by a real `rysh run --share` against a mock model on loopback
// (an OpenAI-compatible server standing in for a local ollama, so no key is
// ever involved), then compare re-runs it. The record runs, and the plain
// `rysh run --replay` in 16, are controls that pass before compare exists:
// they prove the fixture, so the compare assertions are what fail.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/daemontest"
)

// mockUsage is each mock model's usage per call, distinct per model so the
// compare table can only show them by running that model.
var mockUsage = map[string][2]int{"mock-base": {300, 30}, "mock-a": {111, 11}, "mock-b": {222, 22}}

// mockOllama answers /v1/chat/completions, streamed or not. With tool set,
// a conversation that has no tool result yet gets one bash call of tool;
// every other call ends the turn with "DONE".
type mockOllama struct {
	tool string
	srv  *httptest.Server

	mu     sync.Mutex
	models []string
}

func newMockOllama(t *testing.T, tool string) *mockOllama {
	t.Helper()
	m := &mockOllama{tool: tool}
	m.srv = httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockOllama) calls(model string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, s := range m.models {
		if s == model {
			n++
		}
	}
	return n
}

func (m *mockOllama) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/chat/completions" {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Model    string `json:"model"`
		Stream   bool   `json:"stream"`
		Messages []struct {
			Role string `json:"role"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	m.mu.Lock()
	m.models = append(m.models, req.Model)
	m.mu.Unlock()
	u, ok := mockUsage[req.Model]
	if !ok {
		u = [2]int{1, 1}
	}
	callTool := m.tool != ""
	for _, msg := range req.Messages {
		if msg.Role == "tool" {
			callTool = false
		}
	}
	args, _ := json.Marshal(map[string]string{"command": m.tool})
	call := map[string]any{"id": "call_1", "type": "function",
		"function": map[string]any{"name": "bash", "arguments": string(args)}}
	usage := map[string]int{"prompt_tokens": u[0], "completion_tokens": u[1]}

	if !req.Stream {
		msg := map[string]any{"role": "assistant", "content": "DONE"}
		finish := "stop"
		if callTool {
			msg = map[string]any{"role": "assistant", "content": "", "tool_calls": []any{call}}
			finish = "tool_calls"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": msg, "finish_reason": finish}}, "usage": usage})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(v any) {
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "data: %s\n\n", b)
	}
	if callTool {
		call["index"] = 0
		send(map[string]any{"choices": []any{map[string]any{"index": 0,
			"delta": map[string]any{"tool_calls": []any{call}}}}})
		send(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{},
			"finish_reason": "tool_calls"}}})
	} else {
		send(map[string]any{"choices": []any{map[string]any{"index": 0,
			"delta": map[string]any{"content": "DONE"}}}})
		send(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{},
			"finish_reason": "stop"}}})
	}
	send(map[string]any{"choices": []any{}, "usage": usage})
	fmt.Fprint(w, "data: [DONE]\n\n")
}

// compareEnv is one isolated place to run the built binary: its own HOME,
// config (embedded NATS on port 0), approvals file and git repository, with
// the provider set to ollama at the mock and no key of any kind.
type compareEnv struct {
	bin, cfg, repo string
	env            []string
}

func newCompareEnv(t *testing.T, mockURL string) *compareEnv {
	t.Helper()
	bin := daemontest.Binary(t)
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	// Outside the workspace dir: TrustWorkspace refuses an approvals file
	// inside the workspace it trusts.
	approvals := filepath.Join(t.TempDir(), "approvals.json")
	t.Setenv("RYSH_APPROVALS_FILE", approvals)
	cfg := filepath.Join(dir, "rysh.config.yaml")
	yaml := fmt.Sprintf("rysh:\n  session_name: %q\nnats:\n  mode: \"embedded\"\n  port: 0\nprovider:\n  name: \"ollama\"\n",
		fmt.Sprintf("dt-cmp-%d-%d", os.Getpid(), time.Now().UnixNano()%1e6))
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.TrustWorkspace(filepath.Join(dir, ".rysh"), cfg); err != nil {
		t.Fatalf("trust the test config: %v", err)
	}

	repo := filepath.Join(dir, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		full := append([]string{"-C", repo, "-c", "user.email=t@t", "-c", "user.name=t", "-c", "commit.gpgsign=false"}, args...)
		if out, err := exec.Command("git", full...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "a.txt")
	git("commit", "-q", "-m", "base")

	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if name == "HOME" || (strings.HasPrefix(name, "RYSH_") && name != "RYSH_APPROVALS_FILE") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "HOME="+home, "RYSH_NO_ACTIVATION=1", "RYSH_NO_SKILLS=1",
		"RYSH_PROVIDER=ollama", "RYSH_API_URL="+mockURL+"/v1", "RYSH_MODEL=mock-base")
	return &compareEnv{bin: bin, cfg: cfg, repo: repo, env: env}
}

// rysh runs the binary in the repository and returns its combined output and
// exit code.
func (e *compareEnv) rysh(t *testing.T, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(e.bin, append([]string{"--config", e.cfg}, args...)...)
	cmd.Dir = e.repo
	cmd.Env = e.env
	cmd.WaitDelay = 2 * time.Second
	done := make(chan struct{})
	var out []byte
	var err error
	go func() {
		out, err = cmd.CombinedOutput()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(4 * time.Minute):
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("rysh %s timed out\n%s", strings.Join(args, " "), out)
	}
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return string(out), ee.ExitCode()
		}
		t.Fatalf("rysh %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out), 0
}

// compareJSON is the part of compare.json these tests read.
type compareJSON struct {
	Variants []struct {
		Name     string `json:"name"`
		Provider string `json:"provider"`
		Model    string `json:"model"`
		Recorded bool   `json:"recorded"`
		Runs     []struct {
			Status    string `json:"status"`
			ExitCode  int    `json:"exit_code"`
			InTokens  int64  `json:"in_tokens"`
			OutTokens int64  `json:"out_tokens"`
		} `json:"runs"`
	} `json:"variants"`
	Replay *struct {
		Status   string `json:"status"`
		ExitCode int    `json:"exit_code"`
	} `json:"replay"`
}

func readCompareJSON(t *testing.T, path string) compareJSON {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("compare.json not written: %v", err)
	}
	var c compareJSON
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatalf("compare.json does not parse: %v", err)
	}
	return c
}

// 9. Two mock models answer the same recorded task with different usage; the
// table shows both rows with the mocks' token counts, and one replay row. The
// baseline model is never called again.
func TestEvalCompare_E2E_TwoMockModelsAndOneReplay(t *testing.T) {
	m := newMockOllama(t, "")
	e := newCompareEnv(t, m.srv.URL)
	rec := filepath.Join(t.TempDir(), "rec")
	if out, code := e.rysh(t, "run", "reply DONE", "--share", rec, "--timeout", "2m"); code != 0 {
		t.Fatalf("control: recording the baseline: exit %d\n%s", code, out)
	}
	baseCalls := m.calls("mock-base")
	if baseCalls == 0 {
		t.Fatal("control: the baseline run never reached the mock model")
	}

	jsonOut := filepath.Join(t.TempDir(), "compare.json")
	out, code := e.rysh(t, "eval", "compare", rec, "--variant", "a=model:mock-a", "--variant", "b=model:mock-b",
		"--max-cost", "1", "--json", jsonOut, "--timeout", "2m")
	if code != 0 {
		t.Fatalf("eval compare: exit %d; want 0\n%s", code, out)
	}
	if m.calls("mock-base") != baseCalls {
		t.Fatalf("the baseline model was called again (%d -> %d); the baseline is never run live",
			baseCalls, m.calls("mock-base"))
	}
	c := readCompareJSON(t, jsonOut)
	if len(c.Variants) != 3 || c.Variants[0].Name != "baseline" || !c.Variants[0].Recorded ||
		c.Variants[0].Model != "mock-base" || c.Variants[0].Provider != "ollama" {
		t.Fatalf("variants = %+v; want the recorded baseline (ollama, mock-base) first, then a and b", c.Variants)
	}
	if c.Replay == nil || c.Replay.ExitCode != 0 {
		t.Fatalf("replay = %+v; want one replay run, exit 0", c.Replay)
	}
	// Each run's tokens are a whole multiple of its own mock's usage: a run
	// that reached the other model, or no model, cannot pass.
	for i, w := range map[int][2]int64{1: {111, 11}, 2: {222, 22}} {
		v := c.Variants[i]
		if len(v.Runs) != 1 {
			t.Fatalf("variant %s runs = %+v; want 1", v.Name, v.Runs)
		}
		r := v.Runs[0]
		if r.ExitCode != 0 || r.InTokens == 0 || r.InTokens%w[0] != 0 || r.OutTokens%w[1] != 0 {
			t.Fatalf("variant %s run = %+v; want exit 0 and the mock's tokens (%d/%d per call)", v.Name, r, w[0], w[1])
		}
		if !strings.Contains(out, v.Model) {
			t.Fatalf("the table does not show variant %s's model %s:\n%s", v.Name, v.Model, out)
		}
	}
}

// 16. MED-1 (R6, policy half): through the production run seam a tool call the
// policy will not run unattended stops the run with exit 3, for the baseline's
// replay and for a live variant alike; compare itself exits 0 (every planned
// run ran).
func TestEvalCompare_E2E_PolicyDenyExitsThree(t *testing.T) {
	m := newMockOllama(t, "rm -rf build/")
	e := newCompareEnv(t, m.srv.URL)
	rec := filepath.Join(t.TempDir(), "rec")
	if out, code := e.rysh(t, "run", "clean the build dir", "--share", rec, "--timeout", "2m"); code != 3 {
		t.Fatalf("control: a headless run of this tool call must stop gate-blocked (exit 3), got %d\n%s", code, out)
	}
	if out, code := e.rysh(t, "run", "clean the build dir", "--replay", rec, "--timeout", "2m"); code != 3 {
		t.Fatalf("control: its plain replay must stop gate-blocked (exit 3), got %d\n%s", code, out)
	}

	jsonOut := filepath.Join(t.TempDir(), "compare.json")
	out, code := e.rysh(t, "eval", "compare", rec, "--variant", "live=model:mock-a",
		"--max-cost", "1", "--json", jsonOut, "--timeout", "2m")
	if code != 0 {
		t.Fatalf("eval compare: exit %d; want 0 (every planned run ran)\n%s", code, out)
	}
	c := readCompareJSON(t, jsonOut)
	if c.Replay == nil || c.Replay.ExitCode != 3 || c.Replay.Status != "gate_blocked" {
		t.Fatalf("replay = %+v; want gate_blocked, exit 3", c.Replay)
	}
	if len(c.Variants) != 2 || len(c.Variants[1].Runs) != 1 ||
		c.Variants[1].Runs[0].ExitCode != 3 || c.Variants[1].Runs[0].Status != "gate_blocked" {
		t.Fatalf("variants = %+v; want the live run gate_blocked, exit 3", c.Variants)
	}
	if m.calls("mock-a") == 0 {
		t.Fatal("the live variant never reached its model")
	}
}
