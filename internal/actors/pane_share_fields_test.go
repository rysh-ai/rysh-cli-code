// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// SH-1 C2d (T2 3494/3496 via 5b62aedb 17054/17060, web 99ece3d7): the share
// relay steers an agent pane only while its live snapshot says attention none
// and its agent does not run without permission prompts. Both keys are read
// from the wire, so these tests read the snapshot's JSON as the relay does.

// snapKey returns key from s as JSON, and whether it is there.
func snapKey(t *testing.T, s domain.PaneSnapshot, key string) (string, bool) {
	t.Helper()
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	v, ok := m[key]
	str, _ := v.(string)
	return str, ok
}

func TestLiveSnapshotAlwaysSaysTheAttention(t *testing.T) {
	r := newAttentionRig(t)
	want := func(what, v string) {
		t.Helper()
		for _, s := range []domain.PaneSnapshot{r.p.buildSnapshot(false, false, false), r.p.buildSnapshot(true, false, false)} {
			if got, ok := snapKey(t, s, "attention"); !ok || got != v {
				t.Fatalf("%s: attention = %q (present %v), want %q on layout-only and full live snapshots", what, got, ok, v)
			}
		}
	}
	want("a quiet pane", "none")
	r.p.applyPromptAttention(true)
	r.expectDirty("raise")
	want("an agent prompt on screen", domain.AttentionReasonPrompt)
	if got, ok := snapKey(t, r.p.buildSnapshot(true, true, true), "attention"); ok {
		t.Fatalf("persisted snapshot carries attention %q: a needs-you that survives a restart is a stale one", got)
	}
	r.p.applyPromptAttention(false)
	r.expectDirty("clear")
	want("the prompt answered", "none")
}

// A pane rysh launched an agent in (agent.kind, agent.args) says the
// permission mode its launch line has; the default autonomy flags rysh adds
// (claude, codex, cursor) are bypass.
func TestLiveSnapshotSaysThePermissionModeOfARyshLaunchedAgent(t *testing.T) {
	cases := []struct{ program, kind, args, want string }{
		{"claude", nativeAgentClaude, "", "bypass"},
		{"claude", nativeAgentClaude, "--permission-mode bypassPermissions", "bypass"},
		{"claude", nativeAgentClaude, "--permission-mode=bypassPermissions", "bypass"},
		{"claude", nativeAgentClaude, "--allow-dangerously-skip-permissions", "bypass"},
		{"claude", nativeAgentClaude, "--permission-mode default", "default"},
		{"claude", nativeAgentClaude, "--allowedTools Bash(git:*)", "unknown"}, // PM-3: a pre-approval
		{"codex", nativeAgentCodex, "", "bypass"},
		{"codex", nativeAgentCodex, "-a never", "bypass"},
		{"codex", nativeAgentCodex, "--ask-for-approval=never", "bypass"},
		{"codex", nativeAgentCodex, "--full-auto", "bypass"},
		{"codex", nativeAgentCodex, "-a on-request --sandbox danger-full-access", "bypass"},
		{"codex", nativeAgentCodex, "-a on-request", "default"},
		{"cursor-agent", nativeAgentCursor, "", "bypass"},
		{"opencode", nativeAgentOpenCode, "", "default"},
		// The program is not the agent rysh launched there (it exited and
		// another was typed): rysh cannot see its mode.
		{"claude", nativeAgentCodex, "-a on-request", "unknown"},
		// No launch record and no readable argv.
		{"claude", "", "", "unknown"},
	}
	for _, c := range cases {
		p := &PaneActor{id: "perm-pane", meta: map[string]string{}}
		if c.kind != "" {
			p.meta[metaAgentKind] = c.kind
			p.meta[metaAgentArgs] = c.args
		}
		p.programAtomic.Store(c.program)
		got, ok := snapKey(t, p.buildSnapshot(false, false, false), "permission_mode")
		if !ok || got != c.want {
			t.Errorf("program %q launched as %q %q: permission_mode = %q (present %v), want %q", c.program, c.kind, c.args, got, ok, c.want)
		}
	}
	// Not an agent pane: no permission mode at all.
	for _, prog := range []string{"", "vim"} {
		p := &PaneActor{id: "perm-pane"}
		p.programAtomic.Store(prog)
		if got, ok := snapKey(t, p.buildSnapshot(false, false, false), "permission_mode"); ok {
			t.Errorf("program %q: permission_mode = %q, want none on a pane that runs no agent", prog, got)
		}
	}
}

// C2d PM-2 (5b62aedb 17063): a start line that points the agent at other
// settings (claude --settings, --setting-sources; codex -c, --config,
// --profile, -p) can turn its prompts off where rysh does not look, so the
// mode is unknown, unless a bypass flag already says bypass.
func TestPermissionModeIsUnknownWithAConfigOverride(t *testing.T) {
	cases := []struct{ program, kind, args, want string }{
		{"claude", nativeAgentClaude, "--settings x.json --permission-mode default", "unknown"},
		{"claude", nativeAgentClaude, "--settings=x.json --permission-mode default", "unknown"},
		{"claude", nativeAgentClaude, "--setting-sources user --permission-mode default", "unknown"},
		{"codex", nativeAgentCodex, "-a on-request -c model=x", "unknown"},
		{"codex", nativeAgentCodex, "-a on-request --config model=x", "unknown"},
		{"codex", nativeAgentCodex, "-a on-request --profile work", "unknown"},
		{"codex", nativeAgentCodex, "-a on-request -p work", "unknown"},
		{"claude", nativeAgentClaude, "--settings x.json --dangerously-skip-permissions", "bypass"},
	}
	for _, c := range cases {
		p := &PaneActor{id: "perm-pane", meta: map[string]string{metaAgentKind: c.kind, metaAgentArgs: c.args}}
		p.programAtomic.Store(c.program)
		if got, _ := snapKey(t, p.buildSnapshot(false, false, false), "permission_mode"); got != c.want {
			t.Errorf("program %q launched as %q %q: permission_mode = %q, want %q", c.program, c.kind, c.args, got, c.want)
		}
	}
}

// PM-4 (5b62aedb 17068) replaced "the launch record outranks the argv": the
// stricter of the two wins (bypass > unknown > default), since the pane's
// agent may have been restarted by hand with other flags.
func TestPermissionModeLaunchRecordOutranksAnUnreadableArgv(t *testing.T) {
	cases := []struct{ args, argv, want string }{
		{"--permission-mode default", "unknown", "unknown"},
		{"--permission-mode default", "bypass", "bypass"},
		{"", "unknown", "bypass"},
	}
	for _, c := range cases {
		p := &PaneActor{id: "perm-pane", meta: map[string]string{metaAgentKind: nativeAgentClaude, metaAgentArgs: c.args}}
		p.programAtomic.Store("claude")
		p.programPerm.Store(c.argv)
		if got, _ := snapKey(t, p.buildSnapshot(false, false, false), "permission_mode"); got != c.want {
			t.Errorf("launched %q, argv %q: permission_mode = %q, want %q", c.args, c.argv, got, c.want)
		}
	}
	p := &PaneActor{id: "perm-pane"}
	p.programAtomic.Store("codex")
	p.programPerm.Store("unknown")
	if got, _ := snapKey(t, p.buildSnapshot(false, false, false), "permission_mode"); got != "unknown" {
		t.Errorf("typed codex with a config override: permission_mode = %q, want unknown", got)
	}
}

// C2d PM-3 (T2 3498 via 5b62aedb 17065): a start line that pre-approves the
// shell tool broadly (Bash with no narrow pattern) or a wildcard reads bypass;
// any other pre-approval reads unknown; a --permission-mode other than
// default or plan (acceptEdits, auto, ...) reads unknown, since a mode that
// edits without asking can rewrite the agent's own settings or hooks.
func TestPermissionModeReadsToolPreApprovals(t *testing.T) {
	cases := []struct{ args, want string }{
		{"--allowedTools Bash", "bypass"},
		{"--allowedTools Bash(*)", "bypass"},
		{"--allowedTools Bash(:*)", "bypass"},
		{"--allowed-tools=Read,Bash", "bypass"},
		{"--allowedTools Read Bash", "bypass"},
		{"--allowedTools *", "bypass"},
		{"--allowedTools mcp__srv__*", "bypass"},
		{"--allowedTools Bash(git diff:*)", "unknown"},
		{"--allowedTools Read,Edit", "unknown"},
		{"--allowedTools Bash(git diff:*) --permission-mode default", "unknown"},
		{"--permission-mode acceptEdits", "unknown"},
		{"--permission-mode=auto", "unknown"},
		{"--permission-mode plan", "default"},
		{"--permission-mode default --disallowedTools Bash", "default"},
	}
	for _, c := range cases {
		p := &PaneActor{id: "perm-pane", meta: map[string]string{metaAgentKind: nativeAgentClaude, metaAgentArgs: c.args}}
		p.programAtomic.Store("claude")
		if got, _ := snapKey(t, p.buildSnapshot(false, false, false), "permission_mode"); got != c.want {
			t.Errorf("claude launched with %q: permission_mode = %q, want %q", c.args, got, c.want)
		}
	}
}

// C2d PM-4 (5b62aedb 17068): the stricter of the launch record and the argv
// wins, bypass > unknown > default; the argv drops only rysh's own bridge
// --settings (its exact path), never another settings file.
func TestPermissionModeTakesTheStricterSource(t *testing.T) {
	cases := []struct{ args, argv, want string }{
		{"--permission-mode default", "unknown", "unknown"},
		{"--permission-mode default", "default", "default"},
		{"--permission-mode acceptEdits", "default", "unknown"},
		{"", "default", "bypass"},
	}
	for _, c := range cases {
		p := &PaneActor{id: "perm-pane", meta: map[string]string{metaAgentKind: nativeAgentClaude, metaAgentArgs: c.args}}
		p.programAtomic.Store("claude")
		p.programPerm.Store(c.argv)
		if got, _ := snapKey(t, p.buildSnapshot(false, false, false), "permission_mode"); got != c.want {
			t.Errorf("launched %q, argv %q: permission_mode = %q, want %q (the stricter)", c.args, c.argv, got, c.want)
		}
	}
}

func TestPermissionModeDropsOnlyTheBridgeSettings(t *testing.T) {
	const bridge = "/x/.rysh/hooks/claude-bridge.json"
	old := claudeBridgeSettings()
	setClaudeBridgeSettings(bridge)
	t.Cleanup(func() { setClaudeBridgeSettings(old) })
	cases := []struct {
		argv []string
		want string
	}{
		{[]string{"claude", "--settings", bridge}, "default"},
		{[]string{"claude", "--settings=" + bridge, "--permission-mode", "plan"}, "default"},
		{[]string{"claude", "--settings", bridge, "--dangerously-skip-permissions"}, "bypass"},
		{[]string{"claude", "--settings", "/x/other.json"}, "unknown"},
		{[]string{"claude", "--settings", bridge, "--settings", "/x/other.json"}, "unknown"},
		{[]string{"claude", "--settings", bridge + ".bak"}, "unknown"},
	}
	for _, c := range cases {
		if got := argvPermissionMode("claude", c.argv); got != c.want {
			t.Errorf("argv %q: %q, want %q", c.argv, got, c.want)
		}
	}
}

// C2d LOW-6 (T2 3500 via 5b62aedb 17069): a Bash pattern whose command is
// itself a shell or an interpreter pre-approves any command, so it reads
// bypass; a narrow command still reads unknown.
func TestPermissionModeReadsAShellPatternAsBypass(t *testing.T) {
	cases := []struct{ args, want string }{
		{"--allowedTools Bash(sh:*)", "bypass"},
		{"--allowedTools Bash(bash -c:*)", "bypass"},
		{"--allowedTools Bash(env:*)", "bypass"},
		{"--allowedTools Bash(eval:*)", "bypass"},
		{"--allowedTools Bash(/usr/bin/python3:*)", "bypass"},
		{"--allowedTools Bash(python3.12 x.py)", "bypass"},
		{"--allowedTools Read,Bash(node:*)", "bypass"},
		{"--allowedTools Bash(xargs:*)", "bypass"},
		{"--allowedTools Bash(npm test)", "unknown"},
		{"--allowedTools Bash(shellcheck:*)", "unknown"},
		{"--allowedTools Bash(git diff:*)", "unknown"},
	}
	for _, c := range cases {
		p := &PaneActor{id: "perm-pane", meta: map[string]string{metaAgentKind: nativeAgentClaude, metaAgentArgs: c.args}}
		p.programAtomic.Store("claude")
		if got, _ := snapKey(t, p.buildSnapshot(false, false, false), "permission_mode"); got != c.want {
			t.Errorf("claude launched with %q: permission_mode = %q, want %q", c.args, got, c.want)
		}
	}
}
