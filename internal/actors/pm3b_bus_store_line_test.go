// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
)

// PM-3b (design 101, channels' read 4): the daemon passes its own bus store on
// every sandboxed launch line, so the sandbox hides it even when the session
// records live outside the rysh dir (session.dir / RYSH_SESSION_DIR).

func TestPM3bSandboxedLaunchLineCarriesTheBusStore(t *testing.T) {
	withAgentBinary(t, "/opt/rysh/bin/rysh")
	line := nativeAgentSandboxed(nativeAgentSpec{
		Kind: nativeAgentClaude, Sandbox: "dflt", SandboxRyshDir: "/work/p/.rysh",
		Workspace: "/work/p", SandboxBusDataDir: "/data/nats",
	}, "claude --session-id s1")
	if !strings.Contains(line, "--bus-data-dir '/data/nats'") {
		t.Fatalf("launch line without the bus store:\n%s", line)
	}
}

func TestPM3bResumedSandboxedPaneCarriesTheBusStore(t *testing.T) {
	withAgentBinary(t, "/opt/rysh/bin/rysh")
	meta := map[string]string{metaAgentNative: "1", metaAgentKind: "claude", metaAgentCwd: "/work/p"}
	panes := []ansaPane{agentPane("77777777-7777-4777-8777-777777777777", meta)}
	d, _, _ := nativeResumePlanWith(panes, idleProbe, sessionAlwaysExists, nil,
		nativeSandboxPolicy{RyshDir: "/work/p/.rysh", BusDataDir: "/data/nats", Settings: sandbox.Settings{Default: "dflt", Required: true}})
	if len(d) != 1 || !strings.Contains(d[0].Command, "--bus-data-dir '/data/nats'") {
		t.Fatalf("resumed sandboxed pane without the bus store: %+v", d)
	}
}
