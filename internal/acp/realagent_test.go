// SPDX-License-Identifier: Apache-2.0

package acp

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// T3-1b (b2), security-lead AC-1: rysh's ACP client against a REAL agent.
//
// Skipped unless ACP_REAL_AGENT is the agent's command line, space-separated,
// with an absolute binary first (e.g. "/path/agy acp", "/path/grok agent
// stdio"). The user's input is closed at once, so the run proves the
// handshake rysh does on every ##acp start: initialize at ACP 1 with no file
// or terminal access offered, then session/new, or the agent's sign-in list
// when it wants one. Nothing is signed in and no prompt is sent. Run it under
// a sandbox that denies network, so the agent cannot reach its vendor.
func TestRealAgentHandshake(t *testing.T) {
	argv := strings.Fields(os.Getenv("ACP_REAL_AGENT"))
	if len(argv) == 0 {
		t.Skip("ACP_REAL_AGENT unset: no real ACP agent to start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = t.TempDir()
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	user := make(chan string)
	close(user)
	var pane syncBuf
	runErr := Run(ctx, Config{AgentIn: in, AgentOut: out, User: user, Out: &pane, Cwd: cmd.Dir, ClientVersion: "test"})
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	t.Logf("pane:\n%s", pane.String())
	t.Logf("agent stderr (first 400 bytes): %.400s", stderr.String())
	if runErr != nil {
		t.Fatalf("Run: %v", runErr)
	}
	got := pane.String()
	// agentInfo is optional in ACP 1: InitializeResponse requires only
	// protocolVersion (schema/v1/schema.json at agent-client-protocol
	// 927e3186, "in future versions of the protocol, this will be required").
	// grok 1.0.96 answers without it, so rysh prints no "connected to" line;
	// runErr == nil above already proves the initialize answer came back.
	if !strings.Contains(got, "[rysh acp] connected to") {
		t.Logf("the initialize answer named no agent (agentInfo is optional)")
	}
	if !strings.Contains(got, "session ready") && !strings.Contains(got, "asks you to sign in") {
		t.Errorf("session/new neither opened a session nor asked for a sign-in")
	}
}
