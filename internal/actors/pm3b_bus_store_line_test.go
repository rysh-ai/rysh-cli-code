// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"runtime"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// PM-3b (design 101, channels' read 4): the daemon passes its own bus store on
// every sandboxed launch line, so the sandbox hides it even when the session
// records live outside the rysh dir (session.dir / RYSH_SESSION_DIR).
//
// The directories are absolute on the host OS (wintest.AbsPath): the line
// refuses a relative one, and "/work/p" is not absolute on Windows (G10 r5).

// pm3bDirs are the pane, rysh and bus-store directories, and the flag the
// launch line must carry for the bus store, as the line spells it. The flag
// comes from the code under test, so it is pinned here (LOW-1, ledger 15633):
// never empty, and off Windows exactly the literal the test always held.
func pm3bDirs(t *testing.T) (ws, rd, bd, flag string) {
	t.Helper()
	ws, rd, bd = wintest.AbsPath("/work/p"), wintest.AbsPath("/work/p/.rysh"), wintest.AbsPath("/data/nats")
	flag = acpBusDataDirFlag(bd)
	if !strings.Contains(flag, "--bus-data-dir '") {
		t.Fatalf("bus store flag %q: empty or not the quoted --bus-data-dir form", flag)
	}
	if runtime.GOOS != "windows" && flag != " --bus-data-dir '/data/nats'" {
		t.Fatalf("bus store flag %q, want \" --bus-data-dir '/data/nats'\"", flag)
	}
	return ws, rd, bd, flag
}

func TestPM3bSandboxedLaunchLineCarriesTheBusStore(t *testing.T) {
	withAgentBinary(t, "/opt/rysh/bin/rysh")
	ws, rd, bd, flag := pm3bDirs(t)
	line := nativeAgentSandboxed(nativeAgentSpec{
		Kind: nativeAgentClaude, Sandbox: "dflt", SandboxRyshDir: rd,
		Workspace: ws, SandboxBusDataDir: bd,
	}, "claude --session-id s1")
	if !strings.Contains(line, flag) {
		t.Fatalf("launch line without the bus store:\n%s", line)
	}
}

func TestPM3bResumedSandboxedPaneCarriesTheBusStore(t *testing.T) {
	withAgentBinary(t, "/opt/rysh/bin/rysh")
	ws, rd, bd, flag := pm3bDirs(t)
	meta := map[string]string{metaAgentNative: "1", metaAgentKind: "claude", metaAgentCwd: ws}
	panes := []ansaPane{agentPane("77777777-7777-4777-8777-777777777777", meta)}
	d, _, _ := nativeResumePlanWith(panes, idleProbe, sessionAlwaysExists, nil,
		nativeSandboxPolicy{RyshDir: rd, BusDataDir: bd, Settings: sandbox.Settings{Default: "dflt", Required: true}})
	if len(d) != 1 || !strings.Contains(d[0].Command, flag) {
		t.Fatalf("resumed sandboxed pane without the bus store: %+v", d)
	}
}
