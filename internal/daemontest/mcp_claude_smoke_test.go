// SPDX-License-Identifier: Apache-2.0

package daemontest_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/agentenv"
	"github.com/rysh-ai/rysh-cli-code/internal/daemontest"
)

// T3-5b (c): a real Claude Code client drives a session over `rysh mcp serve
// --http`, authenticated the documented way (docs/mcp-serve.md): a
// headersHelper running `rysh mcp headers`, so the token is never in the
// client's config, argv or screen. The policy holds send_input
// (approval.always_gate) and claude sends it with wait_approval, so the
// write waits for a human's y in the TUI, runs once, and the audit names
// caller mcp-http (AU-2). On security-lead ledger 1250's terms: SM-1 opt-in
// only (RYSH_CLAUDE_SMOKE=1; never in AFFECTED, a suite or a default
// slot-run); SM-2 only claude starts through exec-clean --agent claude, run
// by the rysh_local binary RYSH_CLAUDE_SMOKE_EXEC_CLEAN names, and the rest
// keeps the test's own credential-free environment; SM-3 see
// claudeSmokeCmd; SM-4 no token in argv or the log; SM-5 the write ran
// once, after the y, with its audit rows. It spends one short model turn.
func TestMCPHTTPClaudeCodeClientSmoke(t *testing.T) {
	if os.Getenv("RYSH_CLAUDE_SMOKE") != "1" {
		t.Skip("live Claude Code client smoke; set RYSH_CLAUDE_SMOKE=1")
	}
	execClean := os.Getenv("RYSH_CLAUDE_SMOKE_EXEC_CLEAN")
	if fi, err := os.Stat(execClean); !filepath.IsAbs(execClean) || err != nil || fi.Mode()&0o111 == 0 {
		t.Fatal("RYSH_CLAUDE_SMOKE_EXEC_CLEAN must name the rysh_local binary by absolute path (SM-2); nothing started")
	}
	claude, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("no claude on PATH (SKIP, NOT a pass)")
	}
	s := daemontest.Fresh(t)
	pane := splitPaneIDs(t, s)[0]
	if err := os.WriteFile(filepath.Join(s.Dir, ".rysh", "policy.yaml"),
		[]byte("approval:\n  always_gate: [\"mcp_send_input\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.MustSucceed(t, "##policy reload")
	ui := startAWLTUI(t, s)

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	srv := exec.CommandContext(ctx, s.Bin, "--config", s.Config, "mcp", "serve", "--http", "--listen", addr, "--session", s.Name, "--allow-write")
	srv.Dir = s.Dir
	srv.Env = awlEnv()
	errp, err := srv.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = srv.Wait() })
	ready := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(errp)
		for sc.Scan() {
			if strings.Contains(sc.Text(), "serving session") {
				ready <- sc.Text()
			}
		}
	}()
	select {
	case ln := <-ready:
		t.Logf("server: %s", ln)
	case <-time.After(60 * time.Second):
		t.Fatal("rysh mcp serve --http did not start within 60s")
	}

	work := t.TempDir()
	mark := filepath.Join(work, "from-claude")
	cfg := map[string]any{"mcpServers": map[string]any{"rysh": map[string]any{
		"type":          "http",
		"url":           "http://" + addr + "/mcp",
		"headersHelper": claudeSmokeHeadersHelper(s.Bin, s.Config, s.Name),
	}}}
	cfgFile := filepath.Join(work, "mcp.json")
	b, _ := json.Marshal(cfg)
	if err := os.WriteFile(cfgFile, b, 0o600); err != nil {
		t.Fatal(err)
	}
	prompt := fmt.Sprintf("Use the rysh MCP tool send_input exactly once with pane %q, input %q and wait_approval true. Then reply with only the word done.", pane, "printf ok >> "+mark)
	cctx, ccancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer ccancel()
	cl := claudeSmokeCmd(cctx, execClean, claude, prompt, cfgFile, work)
	cl.Env = awlEnv()
	type result struct {
		out []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := cl.CombinedOutput()
		done <- result{out, err}
	}()

	var screen string
	deadline := time.After(3 * time.Minute)
	for screen == "" {
		select {
		case r := <-done:
			t.Fatalf("claude ended before the approval pane showed (exit err %v): %s", r.err, strings.TrimSpace(string(r.out)))
		case <-deadline:
			t.Fatalf("no approval pane within 3m; screen:\n%s", ui.screen())
		case <-time.After(250 * time.Millisecond):
			if sc := ui.screen(); strings.Contains(sc, "sha256=") {
				screen = sc
			}
		}
	}
	t.Logf("screen with the approval pane:\n%s", screen)
	if !strings.Contains(screen, "mcp-http") {
		t.Fatal("the approval pane does not name caller mcp-http")
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("the held write ran before the human's y")
	}
	ui.answer('y')
	r := <-done
	t.Logf("claude -p (exit err %v): %s", r.err, strings.TrimSpace(string(r.out)))
	awlWaitFile(t, mark, "ok", 30*time.Second)
	ui.waitGone(t, "sha256=", 15*time.Second)
	time.Sleep(2 * time.Second)
	if b, _ := os.ReadFile(mark); string(b) != "ok" {
		t.Fatalf("%s = %q, want %q (the write ran once)", mark, b, "ok")
	}

	audit := filepath.Join(s.Dir, ".rysh", "sessions", s.Name, "mcp-audit.jsonl")
	ab, err := os.ReadFile(audit)
	if err != nil {
		t.Fatal(err)
	}
	var statuses []string
	for _, ln := range strings.Split(strings.TrimSpace(string(ab)), "\n") {
		var e struct {
			Caller, Tool, Status string
		}
		if json.Unmarshal([]byte(ln), &e) == nil && e.Tool == "send_input" {
			if e.Caller != "mcp-http" {
				t.Fatalf("audit line %s: want caller mcp-http", ln)
			}
			t.Logf("audit: %s", ln)
			statuses = append(statuses, e.Status)
		}
	}
	if got := strings.Join(statuses, ","); got != "pending,approved" {
		t.Fatalf("send_input audit statuses = %s, want pending,approved (one held write, approved once)", got)
	}
}

// claudeSmokeHeadersHelper is the headersHelper line claude runs to get the
// session token. claude spawns it, so it would inherit claude's account
// (SM-2: nothing inherits claude's env); /usr/bin/env drops both account
// variables before rysh starts.
func claudeSmokeHeadersHelper(bin, config, session string) string {
	return fmt.Sprintf("/usr/bin/env -u %s -u %s %q --config %q mcp headers --session %q",
		agentenv.ClaudeOAuthTokenEnv, agentenv.ClaudeOAuthTokenFDEnv, bin, config, session)
}

// claudeSmokeCmd is the smoke's claude on security-lead ledger 1250's terms:
// started by execClean's exec-clean --agent claude, the only process that
// gets the claude account (SM-2); only rysh's send_input, the built-in tools
// refused, at most 3 turns, in the temp dir (SM-3).
func claudeSmokeCmd(ctx context.Context, execClean, claude, prompt, cfgFile, work string) *exec.Cmd {
	cl := exec.CommandContext(ctx, execClean, "exec-clean", "--agent", "claude", "--", claude, "-p", prompt,
		"--mcp-config", cfgFile, "--strict-mcp-config",
		"--allowedTools", "mcp__rysh__send_input",
		"--disallowedTools", "Bash,Edit,Write,Read,WebFetch,WebSearch",
		"--max-turns", "3",
		"--output-format", "text")
	cl.Dir = work
	return cl
}

// The smoke's claude starts on security-lead ledger 1250's terms, checked
// without starting it. SM-2: only that claude goes through exec-clean --agent
// claude (the one process that gets the claude account), and the
// headersHelper claude spawns, a rysh process, runs without the account.
// SM-3: rysh's send_input is its only tool, the built-in tools are refused,
// its turns are few, and it runs in the temp dir.
func TestClaudeSmokeLaunchKeepsLedger1250Terms(t *testing.T) {
	cmd := claudeSmokeCmd(context.Background(), "/x/rysh_local", "/x/claude", "the prompt", "/w/mcp.json", "/w")
	args := cmd.Args
	head := []string{"/x/rysh_local", "exec-clean", "--agent", "claude", "--", "/x/claude"}
	if cmd.Path != "/x/rysh_local" || len(args) < len(head) || !slices.Equal(args[:len(head)], head) {
		t.Errorf("claude must start as %q ..., got path %q args %q", head, cmd.Path, args)
	}
	flag := func(name string) string {
		for i, a := range args {
			if a == name && i+1 < len(args) {
				return args[i+1]
			}
		}
		return ""
	}
	if !slices.Contains(args, "--strict-mcp-config") {
		t.Errorf("no --strict-mcp-config in %q", args)
	}
	if got := flag("--allowedTools"); got != "mcp__rysh__send_input" {
		t.Errorf("--allowedTools = %q, want only mcp__rysh__send_input", got)
	}
	deny := strings.Split(flag("--disallowedTools"), ",")
	for _, tool := range []string{"Bash", "Edit", "Write", "Read", "WebFetch", "WebSearch"} {
		if !slices.Contains(deny, tool) {
			t.Errorf("--disallowedTools %q lacks %s", deny, tool)
		}
	}
	if n, err := strconv.Atoi(flag("--max-turns")); err != nil || n < 1 || n > 3 {
		t.Errorf("--max-turns = %q, want 1..3", flag("--max-turns"))
	}
	if cmd.Dir != "/w" {
		t.Errorf("claude runs in %q, want the temp dir /w", cmd.Dir)
	}
	h := claudeSmokeHeadersHelper("/x/rysh", "/c/config.yaml", "sess")
	if !strings.HasPrefix(h, "/usr/bin/env ") || !strings.HasSuffix(h, `"/x/rysh" --config "/c/config.yaml" mcp headers --session "sess"`) {
		t.Errorf("headersHelper = %q, want /usr/bin/env ... rysh mcp headers", h)
	}
	for _, name := range []string{agentenv.ClaudeOAuthTokenEnv, agentenv.ClaudeOAuthTokenFDEnv} {
		if !strings.Contains(h, " -u "+name+" ") {
			t.Errorf("headersHelper %q keeps %s", h, name)
		}
	}
}

// awlEnv is the test's environment without the RYSH_* pane and session
// variables of the shell that runs it.
func awlEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		switch strings.SplitN(kv, "=", 2)[0] {
		case "RYSH_SESSION", "RYSH_DIR", "RYSH_PANE", "RYSH_TAB", "RYSH_LANE", "RYSH_STACK":
			continue
		}
		env = append(env, kv)
	}
	return env
}
