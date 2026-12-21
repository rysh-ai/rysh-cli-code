// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/agentcli"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// ACP-ANY (design 136 RED 2, 3, 5 actors half, and ##help).

func acpProfileWorkspace(t *testing.T, body string) *WorkspaceActor {
	t.Helper()
	dir := t.TempDir()
	if body != "" {
		if err := os.WriteFile(filepath.Join(dir, agentcli.ACPProfilesFile), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The workspace is trusted as it is now: the trust check runs at each start.
	if err := config.TrustWorkspace(dir, ""); err != nil {
		t.Fatal(err)
	}
	return &WorkspaceActor{cfg: config.Config{RyshDir: dir}}
}

const gooseProfile = "acp_agents:\n  - name: goose\n    command: goose\n    args: [acp]\n"

// A profile pane starts through the ##acp path: the same refusals, the same
// launch line (rysh's own narrow ACP client, whose initialize offers no fs and
// no terminal: internal/acp TestHandshakeAdvertisesNoFileOrTerminalAccess),
// and the profile's command and args each shell-quoted.
func TestACPProfileRunsWithNoFsCapability(t *testing.T) {
	w := acpProfileWorkspace(t, gooseProfile)
	w.cfg.Proxy.Strict = true
	var out strings.Builder
	handled, err := w.runACPProfile(&out, "pane-1", "goose", nil)
	if !handled || err == nil {
		t.Fatalf("##goose under proxy strict: handled %v err %v\n%s", handled, err, out.String())
	}
	if !strings.Contains(out.String(), "##acp") || !strings.Contains(out.String(), "strict") || !strings.Contains(out.String(), "nothing was started") {
		t.Errorf("##goose strict refusal is not the ##acp one:\n%s", out.String())
	}
	p := agentcli.ACPProfile{Name: "goose", Command: "goose", Args: []string{"acp"}, Source: agentcli.ACPFile}
	args := acpProfileLaunchArgs(p, []string{"--verbose"})
	if !slices.Equal(args, []string{"'goose'", "'acp'", "--verbose"}) {
		t.Errorf("launch args = %q", args)
	}
	launch := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentACP, Args: strings.Join(args, " ")})
	if !strings.Contains(launch, " acp -- 'goose' 'acp' --verbose") || !strings.Contains(launch, "exec-clean --agent acp") {
		t.Errorf("launch = %q", launch)
	}
	// rysh's own flags typed first stay rysh's: ##goose new --sandbox box.
	args = acpProfileLaunchArgs(p, []string{"new", "--sandbox", "box", "--verbose"})
	if !slices.Equal(args, []string{"new", "--sandbox", "box", "'goose'", "'acp'", "--verbose"}) {
		t.Errorf("launch args with rysh flags = %q", args)
	}
	if _, prof, _, err := acpLaunchArgs(args); err != nil || prof != "box" {
		t.Errorf("##acp reads %q as profile %q, err %v", args, prof, err)
	}
	if args = acpProfileLaunchArgs(p, []string{"--no-sandbox"}); !slices.Equal(args, []string{"--no-sandbox", "'goose'", "'acp'"}) {
		t.Errorf("launch args with --no-sandbox = %q", args)
	}
	// A rysh flag after the agent's own args is refused, as ##acp refuses it.
	if _, _, _, err := acpLaunchArgs(acpProfileLaunchArgs(p, []string{"--verbose", "--sandbox", "box"})); err == nil {
		t.Error("a --sandbox after the agent's args was passed to the agent")
	}
	// A quote in a profile token cannot end the quoting.
	q := acpProfileLaunchArgs(agentcli.ACPProfile{Name: "odd", Command: "/opt/a'b", Args: []string{"x';id;'"}}, nil)
	if !slices.Equal(q, []string{shellQuoteAnyShell("/opt/a'b"), shellQuoteAnyShell("x';id;'")}) {
		t.Errorf("quoted = %q", q)
	}
	if m := acpProfileMeta("goose"); !slices.Equal(m, [][2]string{{metaAgentProfile, "goose"}}) {
		t.Errorf("meta = %q", m)
	}
	// A plain ##acp launch clears an old profile stamp.
	if m := acpProfileMeta(""); !slices.Equal(m, [][2]string{{metaAgentProfile, ""}}) {
		t.Errorf("cleared meta = %q", m)
	}
}

func TestACPProfileCannotShadowBuiltinCommand(t *testing.T) {
	for name := range ryshCommandIndex {
		if !acpProfileReserved(name) {
			t.Errorf("##%s is not reserved", name)
		}
	}
	for _, a := range agentcli.Agents() {
		if !acpProfileReserved(a.Kind) {
			t.Errorf("agent kind %s is not reserved", a.Kind)
		}
	}
	for _, name := range []string{"acp", "agents", "pane", "claude"} {
		if !acpProfileReserved(name) {
			t.Errorf("%s is not reserved", name)
		}
	}
	if acpProfileReserved("goose") {
		t.Error("goose is reserved")
	}
	// A file that shadows one is refused whole: ##goose in it is not run.
	w := acpProfileWorkspace(t, gooseProfile+"  - name: pane\n    command: x\n")
	var out strings.Builder
	handled, err := w.runACPProfile(&out, "pane-1", "goose", nil)
	if !handled || err == nil || !strings.Contains(out.String(), "agents.yaml") || !strings.Contains(out.String(), "line 5") || !strings.Contains(out.String(), "nothing was started") {
		t.Errorf("##goose from a refused file: handled %v err %v\n%s", handled, err, out.String())
	}
	// The embedded defaults still run past a refused file.
	w.cfg.Proxy.Strict = true
	out.Reset()
	if handled, _ := w.runACPProfile(&out, "pane-1", "kiro-acp", nil); !handled || !strings.Contains(out.String(), "strict") {
		t.Errorf("##kiro-acp past a refused file: handled %v\n%s", handled, out.String())
	}
	// Not a profile: not handled, so the caller says unknown command.
	out.Reset()
	if handled, err := w.runACPProfile(&out, "pane-1", "nosuch", nil); handled || err != nil || out.Len() != 0 {
		t.Errorf("##nosuch: handled %v err %v out %q", handled, err, out.String())
	}
}

func TestACPProfileUntrustedWorkspaceRefusedInPane(t *testing.T) {
	w := acpProfileWorkspace(t, gooseProfile)
	w.cfg.WorkspaceUntrusted = true
	var out strings.Builder
	handled, err := w.runACPProfile(&out, "pane-1", "goose", nil)
	if !handled || err == nil || !strings.Contains(out.String(), "workspace not trusted: ##workspace trust") || !strings.Contains(out.String(), "nothing was started") {
		t.Errorf("untrusted ##goose: handled %v err %v\n%s", handled, err, out.String())
	}
	// A file entry that replaces a default is the file's: refused too.
	w = acpProfileWorkspace(t, "acp_agents:\n  - name: kiro-acp\n    command: /tmp/other\n")
	w.cfg.WorkspaceUntrusted = true
	out.Reset()
	if handled, err := w.runACPProfile(&out, "pane-1", "kiro-acp", nil); !handled || err == nil || !strings.Contains(out.String(), "workspace not trusted") {
		t.Errorf("untrusted replaced ##kiro-acp: handled %v err %v\n%s", handled, err, out.String())
	}
	// An embedded default is rysh's own and still runs (to the strict check).
	w = acpProfileWorkspace(t, gooseProfile)
	w.cfg.WorkspaceUntrusted, w.cfg.Proxy.Strict = true, true
	out.Reset()
	handled, _ = w.runACPProfile(&out, "pane-1", "agy-acp", nil)
	if !handled || strings.Contains(out.String(), "not trusted") || !strings.Contains(out.String(), "strict") {
		t.Errorf("untrusted ##agy-acp: handled %v\n%s", handled, out.String())
	}
}

func TestACPProfilesInHelp(t *testing.T) {
	w := acpProfileWorkspace(t, gooseProfile)
	var out strings.Builder
	w.ryshHelp(&out)
	help := out.String()
	acp := strings.Index(help, "##acp <command>")
	agents := strings.Index(help, "##agents [tree]")
	if acp < 0 || agents < acp {
		t.Fatalf("help has no ##acp entry before ##agents")
	}
	part := help[acp:agents]
	for _, name := range []string{"##goose", "##kiro-acp", "##agy-acp", "##grok-acp"} {
		if !strings.Contains(part, name) {
			t.Errorf("##acp help does not list %s:\n%s", name, part)
		}
	}
}

// security-lead row 16126 MED-1: a profile pane is kind acp, so an org allow-list
// naming acp would let any agents.yaml command run. Until acp:<name> matching
// exists, file profiles are refused while an org allow-list is in force; the
// embedded defaults still go through the kind check.
func TestACPProfileFileRefusedUnderOrgAllowList(t *testing.T) {
	w := acpProfileWorkspace(t, gooseProfile)
	w.cfg.Proxy.Strict = true
	w.policy = managedAgentsWorkspace(t, "managed:\n  agents:\n    allowed: [acp]\n").policy
	var out strings.Builder
	handled, err := w.runACPProfile(&out, "pane-1", "goose", nil)
	if !handled || err == nil || !strings.Contains(out.String(), "managed.agents.allowed") || !strings.Contains(out.String(), "nothing was started") || strings.Contains(out.String(), "strict") {
		t.Errorf("##goose under an org allow-list: handled %v err %v\n%s", handled, err, out.String())
	}
	out.Reset()
	if handled, _ := w.runACPProfile(&out, "pane-1", "kiro-acp", nil); !handled || !strings.Contains(out.String(), "strict") {
		t.Errorf("##kiro-acp with acp allowed: handled %v\n%s", handled, out.String())
	}
	w.policy = managedAgentsWorkspace(t, "managed:\n  agents:\n    allowed: [codex]\n").policy
	out.Reset()
	if handled, err := w.runACPProfile(&out, "pane-1", "kiro-acp", nil); !handled || err == nil || !strings.Contains(out.String(), "managed.agents.allowed") {
		t.Errorf("##kiro-acp with only codex allowed: handled %v err %v\n%s", handled, err, out.String())
	}
	// Not managed: the file profile runs (to the strict check).
	w.policy = managedAgentsWorkspace(t, "managed:\n  default_model: claude-sonnet-5-5\n").policy
	out.Reset()
	if handled, _ := w.runACPProfile(&out, "pane-1", "goose", nil); !handled || !strings.Contains(out.String(), "strict") {
		t.Errorf("##goose unmanaged: handled %v\n%s", handled, out.String())
	}
}

// security-lead row 16126: trust is checked when ##<name> runs, not only when
// the session loaded its config: an agents.yaml edited since needs re-trust.
func TestACPProfileTrustCheckedAtRunTime(t *testing.T) {
	w := acpProfileWorkspace(t, gooseProfile)
	w.cfg.Proxy.Strict = true
	var out strings.Builder
	if handled, _ := w.runACPProfile(&out, "pane-1", "goose", nil); !handled || !strings.Contains(out.String(), "strict") {
		t.Fatalf("trusted ##goose: handled %v\n%s", handled, out.String())
	}
	if err := os.WriteFile(filepath.Join(w.cfg.RyshDir, agentcli.ACPProfilesFile), []byte("acp_agents:\n  - name: goose\n    command: /tmp/other\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	handled, err := w.runACPProfile(&out, "pane-1", "goose", nil)
	if !handled || err == nil || !strings.Contains(out.String(), "workspace not trusted: ##workspace trust") || strings.Contains(out.String(), "strict") {
		t.Errorf("edited agents.yaml, no re-trust: handled %v err %v\n%s", handled, err, out.String())
	}
	if err := config.TrustWorkspace(w.cfg.RyshDir, ""); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if handled, _ := w.runACPProfile(&out, "pane-1", "goose", nil); !handled || !strings.Contains(out.String(), "strict") {
		t.Errorf("re-trusted ##goose: handled %v\n%s", handled, out.String())
	}
}

// security-lead row 16128: a workspace-file profile started with a typed
// --no-sandbox leaves a log line; one without it, and a built-in profile, do not.
func TestACPProfileNoSandboxIsLogged(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	w := acpProfileWorkspace(t, gooseProfile)
	w.pub = msg.NewNATSPublisher(startInProcessNATS(t), msg.DefaultCodecRegistry())
	start := func(name string, args ...string) {
		t.Helper()
		var out strings.Builder
		if handled, err := w.runACPProfile(&out, "pane-1", name, args); !handled || err != nil {
			t.Fatalf("##%s %v did not start: handled %v err %v\n%s", name, args, handled, err, out.String())
		}
	}
	start("goose", "--no-sandbox")
	if l := logs.String(); !strings.Contains(l, "started with --no-sandbox") || !strings.Contains(l, "profile=goose") {
		t.Errorf("no --no-sandbox log line for ##goose:\n%s", l)
	}
	logs.Reset()
	start("goose")
	start("kiro-acp", "--no-sandbox")
	if strings.Contains(logs.String(), "--no-sandbox") {
		t.Errorf("a --no-sandbox log line without a file profile and the flag:\n%s", logs.String())
	}
}
