// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
)

// SC-E1 part 2: ##opencode and ##cursor are native agent panes.

func TestNativeAgentKindKeepsTheNewKinds(t *testing.T) {
	for _, k := range []string{nativeAgentOpenCode, nativeAgentCursor, nativeAgentClaude, nativeAgentCodex} {
		if got := nativeAgentKind(k); got != k {
			t.Errorf("nativeAgentKind(%q) = %q", k, got)
		}
	}
	if got := nativeAgentKind("whatever"); got != nativeAgentClaude {
		t.Errorf("unknown kind = %q, want claude (unchanged)", got)
	}
}

func TestCursorCommandLines(t *testing.T) {
	launch := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentCursor})
	if !strings.Contains(launch, "cursor-agent --force") || strings.Contains(launch, "--continue") || strings.Contains(launch, "claude") {
		t.Errorf("launch = %q", launch)
	}
	resume := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentCursor, Resume: true, Cwd: "/w"})
	if !strings.Contains(resume, "cursor-agent --continue --force") || !strings.Contains(resume, "cd -- '/w'") {
		t.Errorf("resume = %q", resume)
	}
	own := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentCursor, Args: "--mode=plan"})
	if strings.Contains(own, "--force") || !strings.Contains(own, "--mode=plan") {
		t.Errorf("a user approval choice must not get --force on top: %q", own)
	}
	for _, line := range []string{launch, resume} {
		if !strings.Contains(line, "AWS_ACCESS_KEY_ID") && !strings.Contains(line, "exec-clean --agent cursor") {
			t.Errorf("not scrubbed: %q", line)
		}
	}
}

func TestOpenCodeCommandLines(t *testing.T) {
	launch := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentOpenCode, Args: "--model x/y"})
	if !strings.Contains(launch, "opencode --model x/y") || strings.Contains(launch, "claude") {
		t.Errorf("launch = %q", launch)
	}
	// No resume flag is documented for opencode: a resume starts it again in its directory.
	resume := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentOpenCode, Resume: true, Cwd: "/w", SessionID: "x"})
	if !strings.Contains(resume, "opencode") || strings.Contains(resume, "--continue") || strings.Contains(resume, "x") && strings.Contains(resume, "--session") {
		t.Errorf("resume = %q", resume)
	}
}

func TestNewKindsCarryNoSessionID(t *testing.T) {
	meta := func(string) string { return "" }
	for _, k := range []string{nativeAgentOpenCode, nativeAgentCursor} {
		if sid := nativeAgentSessionID(k, "pane-1", meta); sid != "" {
			t.Errorf("%s session id = %q", k, sid)
		}
		for _, kv := range nativeAgentMeta(k, "/w", "", "", false, "") {
			if kv[0] == metaClaudeSessionID || kv[0] == metaCodexSessionID {
				t.Errorf("%s stamps %s", k, kv[0])
			}
		}
	}
}

func TestResumeSweepBringsBackACursorPaneAsCursor(t *testing.T) {
	p := ansaPane{ID: "pane-c", Meta: map[string]string{metaAgentNative: "1", metaAgentKind: nativeAgentCursor, metaAgentCwd: "/w"}}
	deliveries, _, _ := nativeResumePlan([]ansaPane{p},
		func(string) (string, error) { return "", nil },
		func(string) bool { return true }, nil)
	if len(deliveries) != 1 {
		t.Fatalf("deliveries = %+v", deliveries)
	}
	c := deliveries[0].Command
	if !strings.Contains(c, "cursor-agent --continue") || strings.Contains(c, "claude") {
		t.Errorf("resume command = %q", c)
	}
	// A workspace that requires a sandbox does not get an unsandboxed cursor.
	deliveries, _, _ = nativeResumePlanWith([]ansaPane{p},
		func(string) (string, error) { return "", nil },
		func(string) bool { return true }, nil,
		nativeSandboxPolicy{Settings: sandbox.Settings{Default: "dev", Required: true}})
	if len(deliveries) != 1 || strings.Contains(deliveries[0].Command, "cursor-agent --continue") {
		t.Errorf("sandbox-required resume = %+v", deliveries)
	}
}

func TestNewKindsRefuseRyshFlagsTheyDoNotSupport(t *testing.T) {
	for _, k := range []string{nativeAgentOpenCode, nativeAgentCursor} {
		for _, args := range [][]string{{"--sandbox", "dev"}, {"--prompt-file", "x"}, {"--fresh-session"}} {
			if err := simpleAgentArgsCheck(k, args); err == nil {
				t.Errorf("%s %v accepted", k, args)
			}
		}
		if err := simpleAgentArgsCheck(k, []string{"--model", "m"}); err != nil {
			t.Errorf("%s plain args refused: %v", k, err)
		}
	}
}
