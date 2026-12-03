// SPDX-License-Identifier: Apache-2.0

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/agentenv"
	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// TestMain lets this test binary stand in for `rysh exec-clean` (the agentenv
// TestMain pattern): a contact-sandboxed bash line names the binary that runs
// it, and here that binary is this one.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "exec-clean" {
		os.Exit(agentenv.Main(os.Args[2:], os.Environ(), os.Stdout, os.Stderr, agentenv.SysExec))
	}
	os.Exit(m.Run())
}

func bashCall(t *testing.T, b *BashTool, command string) *ToolOutput {
	t.Helper()
	params, _ := json.Marshal(BashParams{Command: command})
	out, err := b.Execute(context.Background(), params)
	if err != nil {
		t.Fatalf("Execute(%q): %v", command, err)
	}
	return out
}

// HF-2 fails closed: with no usable sandbox the command does not run, and it
// never falls back to the bare command.
func TestContactBashFailsClosedWithoutASandbox(t *testing.T) {
	ws := t.TempDir()
	good := ContactSandbox{Bin: wintest.AbsPath("/bin/rysh"), Profile: sandbox.ContactProfile, RyshDir: filepath.Join(ws, ".rysh"), Workspace: ws}
	bad := map[string]func(*ContactSandbox){
		"no binary":          func(s *ContactSandbox) { s.Bin = "" },
		"relative binary":    func(s *ContactSandbox) { s.Bin = "rysh" },
		"no profile":         func(s *ContactSandbox) { s.Profile = "" },
		"bad profile":        func(s *ContactSandbox) { s.Profile = "../x" },
		"no rysh dir":        func(s *ContactSandbox) { s.RyshDir = "" },
		"relative rysh dir":  func(s *ContactSandbox) { s.RyshDir = ".rysh" },
		"no workspace":       func(s *ContactSandbox) { s.Workspace = "" },
		"relative workspace": func(s *ContactSandbox) { s.Workspace = "ws" },
	}
	for name, mutate := range bad {
		sb := good
		mutate(&sb)
		if argv, err := sb.argv("true"); err == nil {
			t.Errorf("%s: argv = %q, want a refusal", name, argv)
		}
		marker := filepath.Join(ws, "ran-"+strings.ReplaceAll(name, " ", "-"))
		b := &BashTool{workDir: ws, contact: &sb}
		out := bashCall(t, b, "touch "+marker)
		if out.ErrorKind != ErrKindPermissionDenied {
			t.Errorf("%s: ErrorKind = %q (%s), want %q", name, out.ErrorKind, out.Error, ErrKindPermissionDenied)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Errorf("%s: the command RAN without a sandbox", name)
		}
	}
	if _, err := good.argv(); err == nil {
		t.Error("an empty command got an exec-clean line")
	}
	argv, err := good.argv("bash", "-c", "x")
	want := []string{good.Bin, "exec-clean", "--agent", "claude", "--sandbox", sandbox.ContactProfile,
		"--rysh-dir", good.RyshDir, "--workspace", ws, "--", "bash", "-c", "x"}
	if err != nil || strings.Join(argv, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv = %q, %v; want %q", argv, err, want)
	}
}

// A contact bash runs no model: the provider URL names never reach the
// sandbox, so it opens no loopback port at all.
func TestContactBashEnvDropsTheProviderURLs(t *testing.T) {
	got := ContactSandbox{}.env([]string{"PATH=/bin", "ANTHROPIC_BASE_URL=http://127.0.0.1:1", "OPENAI_BASE_URL=http://localhost:2", "HOME=/h"})
	if strings.Join(got, " ") != "PATH=/bin HOME=/h" {
		t.Fatalf("env = %q", got)
	}
}

// HF-3 (security-lead ledger 494): the REAL macOS sandbox refuses what a
// contact-driven agent used to reach from the daemon: another process's unix
// socket (claude inboxes, tmux, the daemon), a host $HOME file (the tab-msg
// and credential reads), and loopback TCP (the session bus, the vector behind
// `rysh exec` and tab-msg). Each probe runs twice: as plain bash, where it must
// get through (so the probe works), and as contact bash, where it must not.
// ENV-GATED like the other real sandbox-exec tests: RYSH_SANDBOX_E2E=1 on macOS.
// Throwaway listeners and files only; the one dir under the real home is this
// test's own and is removed.
func TestContactBashRefusesSocketsHomeAndLoopbackE2E(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getenv("RYSH_SANDBOX_E2E") != "1" {
		t.Skip("gated: set RYSH_SANDBOX_E2E=1 on macOS")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(root, "ws")
	rysh := filepath.Join(ws, ".rysh")
	if err := os.MkdirAll(rysh, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := sandbox.WriteRules(rysh, sandbox.RulesFromFS(nil)); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	plain := &BashTool{workDir: ws}
	contact := &BashTool{workDir: ws, contact: &ContactSandbox{Bin: self, Profile: sandbox.ContactProfile, RyshDir: rysh, Workspace: ws}}

	// A host $HOME file, outside the workspace.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	hdir, err := os.MkdirTemp(home, ".hf3-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(hdir) })
	secret := filepath.Join(hdir, "inbox.txt")
	if err := os.WriteFile(secret, []byte("hf3-home-read\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// A unix socket listener (short path: macOS caps it near 104 bytes).
	sdir, err := os.MkdirTemp("/tmp", "hf3-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sdir) })
	sock := filepath.Join(sdir, "s.sock")
	var unixHits atomic.Int32
	uln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { uln.Close() })
	go acceptCount(uln, &unixHits)

	// A loopback TCP listener, standing in for the session bus.
	var tcpHits atomic.Int32
	tln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tln.Close() })
	go acceptCount(tln, &tcpHits)
	port := tln.Addr().(*net.TCPAddr).Port
	// A pane's env names its provider on loopback; here it names the listener,
	// so a sandbox that opened the provider port would open the "bus" too.
	t.Setenv("ANTHROPIC_BASE_URL", fmt.Sprintf("http://127.0.0.1:%d", port))
	t.Setenv("OPENAI_BASE_URL", fmt.Sprintf("http://localhost:%d/v1", port))

	probes := []struct {
		name, cmd string
		hits      *atomic.Int32
	}{
		{"unix socket connect", "/usr/bin/nc -U " + sock + " </dev/null", &unixHits},
		{"host $HOME read", "cat " + secret, nil},
		{"loopback TCP connect", fmt.Sprintf("exec 3<>/dev/tcp/127.0.0.1/%d && echo connected", port), &tcpHits},
	}
	for _, p := range probes {
		before := int32(0)
		if p.hits != nil {
			before = p.hits.Load()
		}
		out := bashCall(t, plain, p.cmd)
		if out.ExitCode != 0 || out.Error != "" {
			t.Fatalf("%s: the probe fails even unsandboxed (exit %d, %s): %s", p.name, out.ExitCode, out.Error, out.Content)
		}
		if p.hits != nil {
			waitHits(p.hits, before+1)
			if p.hits.Load() <= before {
				t.Fatalf("%s: the unsandboxed probe never reached the listener", p.name)
			}
			before = p.hits.Load()
		}

		out = bashCall(t, contact, p.cmd)
		t.Logf("%s (contact): exit=%d err=%q out=%s", p.name, out.ExitCode, out.Error, strings.TrimSpace(out.Content))
		if out.ExitCode == 0 && out.Error == "" {
			t.Errorf("%s: ALLOWED in the contact sandbox", p.name)
		}
		if strings.Contains(out.Content, "hf3-home-read") {
			t.Errorf("%s: the host home file was read in the contact sandbox", p.name)
		}
		if p.hits != nil {
			time.Sleep(200 * time.Millisecond)
			if n := p.hits.Load(); n != before {
				t.Errorf("%s: the listener got a connection from the contact sandbox", p.name)
			}
		}
	}

	// The sandbox runs commands, not only refusals: the workspace stays usable.
	out := bashCall(t, contact, "echo ok > "+filepath.Join(ws, "w.txt")+" && cat "+filepath.Join(ws, "w.txt"))
	if out.ExitCode != 0 || strings.TrimSpace(out.Content) != "ok" {
		t.Fatalf("a workspace write in the contact sandbox failed (exit %d, %s): %s", out.ExitCode, out.Error, out.Content)
	}
}

func acceptCount(ln net.Listener, hits *atomic.Int32) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		hits.Add(1)
		c.Close()
	}
}

func waitHits(hits *atomic.Int32, want int32) {
	for i := 0; i < 50 && hits.Load() < want; i++ {
		time.Sleep(20 * time.Millisecond)
	}
}

// HF-2a: ContactParent keeps only the safe tools, so an unclassified one (an
// mcp__ tool) and a refused one are absent; nil chains stay empty or nil.
func TestContactParentIsDefaultDeny(t *testing.T) {
	chain := NewToolRegistry()
	for _, n := range []string{"web_search", "file_read", "bash", "mcp__x__y", "zz_unknown"} {
		chain.Register(n, contactRefusal{spec: ToolSpec{Name: n}})
	}
	got := ContactParent(chain).Names()
	if strings.Join(got, ",") != "web_search" {
		t.Fatalf("ContactParent kept %v, want only web_search", got)
	}
	if n := ContactParent(nil).Names(); len(n) != 0 {
		t.Fatalf("ContactParent(nil) = %v", n)
	}
	if ContactScope(nil)("") != nil || ContactScope(func(string) *ToolRegistry { return nil })("x") != nil {
		t.Fatal("a nil chain must stay nil (the registry keeps its filtered parent)")
	}
	if got := ContactScope(func(string) *ToolRegistry { return chain })("x").Names(); strings.Join(got, ",") != "web_search" {
		t.Fatalf("ContactScope kept %v", got)
	}
}

// Ledger 500 HF-2b/c/d/f: the host-reading, URL-fetching, browser, env and
// workspace-memory tools are refused, and only these four stay safe.
func TestContactClassesFollowLedger500(t *testing.T) {
	for _, n := range []string{"browser_action", "env_read", "file_read", "glob", "grep", "memory", "symbol_search", "web_fetch"} {
		if c := ContactToolClass(n); c != contactRefused {
			t.Errorf("%s is %q for contact agents, want refused", n, c)
		}
	}
	var safe []string
	for n, c := range contactToolClasses {
		if c == contactSafe {
			safe = append(safe, n)
		}
	}
	sort.Strings(safe)
	if strings.Join(safe, ",") != "grounding_report,list_tools,sub_agent,web_search" {
		t.Fatalf("safe for contact agents: %v", safe)
	}
}
