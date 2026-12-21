// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// T3-1b (c): ##pi, ##muse and ##fx are native agent panes on the simple path.
// None is governed by the rysh proxy, none gets an approval-bypass flag.

var t3bKinds = []string{nativeAgentPi, nativeAgentMuse, nativeAgentFx}

func TestNativeAgentKindKeepsT3bKinds(t *testing.T) {
	for _, k := range t3bKinds {
		if got := nativeAgentKind(k); got != k {
			t.Errorf("nativeAgentKind(%q) = %q", k, got)
		}
		if !isSimpleAgent(k) {
			t.Errorf("%s is not on the simple path", k)
		}
		// ADAPTERS-REST: pi and fx are governed with their adapters; muse
		// documents no endpoint, so no adapter list governs it.
		if got := simpleAgentUngoverned(k, func(string) bool { return true }); got != (k == nativeAgentMuse) {
			t.Errorf("%s ungoverned with every adapter on = %v", k, got)
		}
		if !simpleAgentUngoverned(k, func(string) bool { return false }) {
			t.Errorf("%s reads as governed with no adapter on", k)
		}
	}
}

func TestT3bCommandLinesAddNoBypassFlag(t *testing.T) {
	for _, c := range []struct {
		kind, launch, resume string
		bypass               []string
	}{
		// pi-mono docs/cli.md: -c/--continue = most recent session for this dir.
		// Pi has no approval flags at all (docs/security.md).
		{nativeAgentPi, "pi", "pi --continue", []string{"--approve", "-a"}},
		// dev.meta.ai/docs/muse-code: no resume flag (only /resume --last
		// inside the session), so a restore starts muse fresh in its dir.
		{nativeAgentMuse, "muse", "", []string{"--yolo", "--disable-approval", "--disable-sandbox", "--approval-mode", "--trust-workspace"}},
		// fx.sh/docs/using-fx/cli: -c/--continue; --full-access/--yolo/--permission-mode.
		{nativeAgentFx, "fx", "fx --continue", []string{"--full-access", "--yolo", "--permission-mode", "--auto", "--ask"}},
	} {
		launch := nativeAgentCommand(nativeAgentSpec{Kind: c.kind})
		resume := nativeAgentCommand(nativeAgentSpec{Kind: c.kind, Resume: true, Cwd: "/w"})
		if !strings.Contains(launch, " -- "+c.launch) && !strings.Contains(launch, " "+c.launch) {
			t.Errorf("%s launch = %q", c.kind, launch)
		}
		if !strings.Contains(resume, "cd -- '/w'") || !strings.Contains(resume, " "+c.launch) {
			t.Errorf("%s resume = %q", c.kind, resume)
		}
		if c.resume != "" && (!strings.Contains(resume, c.resume) || strings.Contains(launch, c.resume)) {
			t.Errorf("%s resume flag: launch %q resume %q", c.kind, launch, resume)
		}
		if c.resume == "" && (strings.Contains(resume, "--continue") || strings.Contains(resume, "--resume")) {
			t.Errorf("%s resume names a flag muse does not document: %q", c.kind, resume)
		}
		for _, line := range []string{launch, resume} {
			for _, b := range c.bypass {
				if strings.Contains(line, " "+b) {
					t.Errorf("%s line carries %s: %q", c.kind, b, line)
				}
			}
			if strings.Contains(line, "claude") || !strings.Contains(line, "exec-clean --agent "+c.kind) {
				t.Errorf("%s line not scrubbed as itself: %q", c.kind, line)
			}
		}
		own := nativeAgentCommand(nativeAgentSpec{Kind: c.kind, Args: c.bypass[0]})
		if !strings.Contains(own, c.bypass[0]) {
			t.Errorf("%s dropped the user's own flag: %q", c.kind, own)
		}
	}
}

func TestT3bApprovalNotesSayWhatTheAgentDoes(t *testing.T) {
	// Pi asks nothing before its tools run and has no sandbox: say so, never "on".
	if n := nativeAgentApprovalNote(nativeAgentPi, ""); !strings.HasPrefix(n, "off") || !strings.Contains(n, "no approval") || !strings.Contains(n, "sandbox") {
		t.Errorf("pi note = %q", n)
	}
	for _, k := range []string{nativeAgentMuse, nativeAgentFx} {
		if n := nativeAgentApprovalNote(k, ""); !strings.HasPrefix(n, "on") || !strings.Contains(n, "rysh adds no") {
			t.Errorf("%s note = %q", k, n)
		}
	}
	if n := nativeAgentApprovalNote(nativeAgentMuse, "--yolo"); !strings.HasPrefix(n, "yours") {
		t.Errorf("muse --yolo note = %q", n)
	}
	if n := nativeAgentApprovalNote(nativeAgentFx, "--permission-mode=full-access"); !strings.HasPrefix(n, "yours") {
		t.Errorf("fx --permission-mode note = %q", n)
	}
}

func TestT3bKindsRefuseRyshFlagsTheyDoNotSupport(t *testing.T) {
	for _, k := range t3bKinds {
		for _, args := range [][]string{{"--sandbox", "dev"}, {"--prompt-file", "x"}, {"--fresh-session"}} {
			if err := simpleAgentArgsCheck(k, args); err == nil {
				t.Errorf("%s %v accepted", k, args)
			}
		}
	}
}

// Refused at launch under proxy strict, even with every adapter turned on,
// before the pane is probed (no transport: a probe would panic).
func TestT3bStrictLaunchRefusal(t *testing.T) {
	strict := &WorkspaceActor{cfg: config.Config{RyshDir: t.TempDir()}}
	strict.cfg.Proxy.Strict = true
	// muse with every adapter named; pi and fx with only the others' adapters
	// (with their own on they start, TestStrictPiAndFxNeedTheirAdapters).
	strict.cfg.Proxy.Adapters = []string{"grok", "muse"}
	for _, k := range t3bKinds {
		var out strings.Builder
		if err := strict.handleNativeAgentCommand(&out, "pane-1", k, nil); err == nil {
			t.Errorf("##%s started under proxy strict", k)
		}
		want := "cannot govern ##" + k
		if k != nativeAgentMuse {
			want = "add " + k + " to [proxy] adapters"
		}
		if !strings.Contains(out.String(), want) || !strings.Contains(out.String(), "nothing was started") {
			t.Errorf("##%s strict refusal:\n%s", k, out.String())
		}
	}
}

// A strict restore without their adapter does not bring them back; a plain
// restore brings each back as itself.
func TestT3bResume(t *testing.T) {
	all := func(string) bool { return true }
	for kind, want := range map[string]string{nativeAgentPi: "pi --continue", nativeAgentMuse: "exec-clean --agent muse", nativeAgentFx: "fx --continue"} {
		p := ansaPane{ID: "pane-" + kind, Meta: map[string]string{metaAgentNative: "1", metaAgentKind: kind, metaAgentCwd: "/w"}}
		// Strict with no adapter on: none comes back (pi and fx with theirs on:
		// TestStrictPiAndFxNeedTheirAdapters).
		none := func(string) bool { return false }
		d, _, _ := nativeResumePlanWith([]ansaPane{p}, func(string) (string, error) { return "", nil }, all, nil,
			nativeSandboxPolicy{ProxyStrict: true, ProxyAdapted: none})
		if len(d) != 1 || !strings.Contains(d[0].Command, "strict") || strings.Contains(d[0].Command, "exec-clean") {
			t.Errorf("%s strict resume = %+v", kind, d)
		}
		d, _, _ = nativeResumePlan([]ansaPane{p}, func(string) (string, error) { return "", nil }, all, nil)
		if len(d) != 1 || !strings.Contains(d[0].Command, want) || strings.Contains(d[0].Command, "claude") {
			t.Errorf("%s resume = %+v", kind, d)
		}
	}
}

func TestT3bModeFlags(t *testing.T) {
	for _, c := range []struct {
		kind string
		m    agentMode
		want string
	}{
		// pi-mono docs/cli.md: --model, --thinking off..max.
		{nativeAgentPi, agentMode{Model: "anthropic/claude-sonnet-4", Effort: "high"}, "--thinking high --model anthropic/claude-sonnet-4"},
		// dev.meta.ai/docs/muse-code/configuration: --model, --reasoning-effort.
		{nativeAgentMuse, agentMode{Model: "muse-spark-1.2", Effort: "xhigh"}, "--reasoning-effort xhigh --model muse-spark-1.2"},
		// fx.sh/docs/using-fx/cli: --model.
		{nativeAgentFx, agentMode{Model: "openai/gpt-5"}, "--model openai/gpt-5"},
	} {
		if f, err := agentModeFlags(c.kind, c.m); err != nil || strings.Join(f, " ") != c.want {
			t.Errorf("%s = %v, %v; want %q", c.kind, f, err, c.want)
		}
	}
	// fx documents --effort but not its levels; muse's Meta provider rejects none.
	if _, err := agentModeFlags(nativeAgentFx, agentMode{Effort: "high"}); err == nil {
		t.Error("fx took an effort level rysh has no source for")
	}
	if _, err := agentModeFlags(nativeAgentMuse, agentMode{Effort: "none"}); err == nil {
		t.Error("muse took effort none")
	}
	for _, k := range t3bKinds {
		if _, err := agentModeFlags(k, agentMode{Plan: true}); err == nil {
			t.Errorf("%s took a plan flag", k)
		}
	}
}
