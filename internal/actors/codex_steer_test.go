// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package actors

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/agentenv"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/courier"
)

// N3-CX Codex (out/n3/N3-CX-codex-steer-design.md): ##codex --steerable runs
// the TUI on a rysh-owned app-server through `rysh codex-host`; the daemon
// adopts the socket from a one-use 0600 handoff in its 0700 dir and stamps
// codex.app_server, and the courier steers only a socket it adopted.

func TestNativeAgentStripSteerable(t *testing.T) {
	rest, on := nativeAgentStripSteerable([]string{"-m", "o3", "--steerable", "--search"})
	if !on || strings.Join(rest, " ") != "-m o3 --search" {
		t.Fatalf("rest=%v on=%v", rest, on)
	}
	if rest, on := nativeAgentStripSteerable([]string{"-m", "o3"}); on || len(rest) != 2 {
		t.Fatalf("no flag: rest=%v on=%v", rest, on)
	}
}

func TestCodexSteerLaunchPlanAndCommand(t *testing.T) {
	base, err := os.MkdirTemp("", "cxa") // short: the socket path is capped near 104 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	dir := filepath.Join(base, "codex")
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "p1.json"), []byte("stale"), 0o600)
	l := prepareCodexSteerLaunch(base, "p1")
	if l.Handoff != filepath.Join(dir, "p1.json") {
		t.Fatalf("launch = %+v", l)
	}
	if di, _ := os.Stat(dir); di.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", di.Mode().Perm())
	}
	if _, err := os.Stat(l.Handoff); !os.IsNotExist(err) {
		t.Fatal("a stale handoff was left for the new launch to adopt")
	}
	if len(l.Meta) != 1 || l.Meta[0] != [2]string{courier.MetaCodexAppServer, ""} {
		t.Fatalf("a launch must clear the old stamp until the new server is adopted: %v", l.Meta)
	}
	cmd := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentCodex, Args: "-m o3", CodexSteer: l})
	if !strings.Contains(cmd, " codex-host --handoff '"+l.Handoff+"' -- codex ") || strings.Contains(cmd, "--steerable") || strings.Contains(cmd, "ws://") {
		t.Fatalf("command = %q", cmd)
	}
	// The codex-host branch keeps codex's exact-name scrub (ORDER-64), and a
	// host without rysh runs plain codex with the same scrub.
	if sp := agentenv.StaticPrefix(); strings.Count(cmd, sp) != 2 || !strings.Contains(cmd, "|| "+sp+" codex ") {
		t.Fatalf("scrub: %q", cmd)
	}
	// Under a sandbox there is no steerable launch: plain sandboxed codex.
	sbx := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentCodex, CodexSteer: l, Sandbox: "agent", SandboxRyshDir: base, Workspace: base})
	if strings.Contains(sbx, "codex-host") {
		t.Fatalf("sandboxed: %q", sbx)
	}
	// Off: no rysh dir, or a dir that cannot be made private.
	if l := prepareCodexSteerLaunch("", "p1"); l.Handoff != "" || !strings.Contains(l.Note, "off") {
		t.Fatalf("no rysh dir: %+v", l)
	}
	if l := prepareCodexSteerLaunch(filepath.Join(base, strings.Repeat("d", 110)), "p1"); l.Handoff != "" || !strings.Contains(l.Note, "off") {
		t.Fatalf("socket path too long: %+v", l)
	}
}

func TestAdoptCodexSteerHandoff(t *testing.T) {
	base, err := os.MkdirTemp("", "cxb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	l := prepareCodexSteerLaunch(base, "p1")
	sock := strings.TrimSuffix(l.Handoff, ".json") + ".sock"
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	write := func(body string, mode os.FileMode) {
		_ = os.Remove(l.Handoff)
		if err := os.WriteFile(l.Handoff, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		_ = os.Chmod(l.Handoff, mode)
	}
	t.Cleanup(func() { forgetCodexSteerServer("p1") })

	write(`{"socket":"`+sock+`"}`, 0o644)
	if _, err := adoptCodexSteerHandoff("p1", l.Handoff, time.Second); err == nil || courier.CodexAppServer("p1") != "" {
		t.Fatal("adopted a handoff others can read")
	}
	write(`{"socket":"/tmp/elsewhere.sock"}`, 0o600)
	if _, err := adoptCodexSteerHandoff("p1", l.Handoff, time.Second); err == nil || courier.CodexAppServer("p1") != "" {
		t.Fatal("adopted a socket outside the pane's own path")
	}
	if _, err := adoptCodexSteerHandoff("p1", l.Handoff, 100*time.Millisecond); err == nil {
		t.Fatal("no handoff: want an error")
	}
	write(`{"socket":"`+sock+`"}`, 0o600)
	meta, err := adoptCodexSteerHandoff("p1", l.Handoff, time.Second)
	if err != nil || len(meta) != 1 || meta[0] != [2]string{courier.MetaCodexAppServer, sock} {
		t.Fatalf("meta=%v err=%v", meta, err)
	}
	if courier.CodexAppServer("p1") != sock || courier.CodexAppServer("p2") != "" {
		t.Fatal("the courier does not see the adopted socket for this pane only")
	}
	if _, err := os.Stat(l.Handoff); !os.IsNotExist(err) {
		t.Fatal("the handoff was not removed after it was read")
	}
	// A relaunch forgets it until the new server is adopted.
	prepareCodexSteerLaunch(base, "p1")
	if courier.CodexAppServer("p1") != "" {
		t.Fatal("a relaunch kept the old socket")
	}
}

// A pane must not point the courier at another socket: only the daemon stamps it.
func TestCodexAppServerMetaIsReserved(t *testing.T) {
	if why := metaKeyReserved(courier.MetaCodexAppServer); !strings.Contains(why, "reserved") {
		t.Fatalf("codex.app_server is not reserved: %q", why)
	}
}

// --steerable is codex's alone: every other kind refuses it before the pane is
// probed (no transport here, so a launch that went further would panic), and
// it never reaches the other CLI as an argument.
func TestSteerableIsRefusedForOtherAgents(t *testing.T) {
	w := &WorkspaceActor{cfg: config.Config{RyshDir: t.TempDir()}}
	for _, k := range []string{nativeAgentClaude, nativeAgentOpenCode, nativeAgentCursor} {
		var out strings.Builder
		if err := w.handleNativeAgentCommand(&out, "pane-1", k, []string{"--steerable"}); err == nil || !strings.Contains(out.String(), "--steerable is for ##codex only") {
			t.Errorf("##%s --steerable: err=%v out=%q", k, err, out.String())
		}
	}
}
