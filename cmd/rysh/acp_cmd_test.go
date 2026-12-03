// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// runFakeACPAgent is this test binary acting as an ACP agent on its stdio
// (TestMain, RYSH_TEST_FAKE_ACP_AGENT). "ok" answers one prompt with "pong";
// "die" writes to stderr and exits before answering anything.
func runFakeACPAgent(mode string) int {
	if mode == "die" {
		fmt.Fprintln(os.Stderr, "fake agent: boom \x1b]0;title\x07")
		return 3
	}
	in := bufio.NewScanner(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	for in.Scan() {
		var m map[string]any
		if json.Unmarshal(in.Bytes(), &m) != nil {
			continue
		}
		reply := func(result any) { out.Encode(map[string]any{"jsonrpc": "2.0", "id": m["id"], "result": result}) }
		switch m["method"] {
		case "initialize":
			reply(map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "fake-acp", "version": "0.0.1"}})
		case "session/new":
			cwd, _ := m["params"].(map[string]any)["cwd"].(string)
			reply(map[string]any{"sessionId": "s-" + fmt.Sprint(len(cwd) > 0 && strings.HasPrefix(cwd, "/"))})
		case "session/prompt":
			out.Encode(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
				"sessionId": "s-true", "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "pong"}}}})
			reply(map[string]any{"stopReason": "end_turn"})
		}
	}
	return 0
}

func TestACPCmdRunsAnAgentProcess(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	t.Setenv("RYSH_TEST_FAKE_ACP_AGENT", "ok")
	var out, errb strings.Builder
	rc := runACPMain([]string{"--", self}, strings.NewReader("ping\n"), &out, &errb)
	if rc != 0 {
		t.Fatalf("rc = %d\nout:\n%s\nerr:\n%s", rc, out.String(), errb.String())
	}
	for _, want := range []string{"connected to fake-acp", "pong"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out.String())
		}
	}
}

func TestACPCmdShowsADyingAgentsStderrClean(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	t.Setenv("RYSH_TEST_FAKE_ACP_AGENT", "die")
	var out, errb strings.Builder
	rc := runACPMain([]string{self}, strings.NewReader(""), &out, &errb)
	if rc == 0 || !strings.Contains(errb.String(), "boom") || strings.Contains(errb.String(), "\x1b") {
		t.Errorf("rc = %d, stderr = %q", rc, errb.String())
	}
}

func TestACPCmdUsageAndMissingAgent(t *testing.T) {
	var out, errb strings.Builder
	if rc := runACPMain(nil, strings.NewReader(""), &out, &errb); rc != 2 || !strings.Contains(errb.String(), "usage") {
		t.Errorf("no command: rc = %d, %q", rc, errb.String())
	}
	errb.Reset()
	if rc := runACPMain([]string{"--", "/nonexistent/acp-agent"}, strings.NewReader(""), &out, &errb); rc == 0 || !strings.Contains(errb.String(), "/nonexistent/acp-agent") {
		t.Errorf("missing agent: rc = %d, %q", rc, errb.String())
	}
}
