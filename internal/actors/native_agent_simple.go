// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/agentcli"
	"github.com/rysh-ai/rysh-cli-code/internal/agentenv"
	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
)

// native_agent_simple.go — SC-E1. `##opencode` and `##cursor`: OpenCode and
// Cursor's agent as native panes, resumed after a session stop/start like
// `##claude` / `##codex`, but simpler, because neither has what those two
// rely on:
//
//	- no session id: Cursor's agent resumes with --continue (its documented
//	  "continue the previous session"); a restored OpenCode pane starts
//	  OpenCode again in its directory (a ##opencode launch runs it on a
//	  private server under a session rysh chose: opencode_server.go);
//	- no sandbox profile and no first-prompt file: those flags are refused
//	  rather than ignored, and a workspace that requires a sandbox does not get
//	  an unsandboxed one on restore. ##acp, ##cursor (CURSOR-GOV) and ##kiro
//	  (KIRO-GOV) take rysh's --sandbox; a sandboxed ##cursor or ##kiro is a
//	  governed pane: its shell commands pass the rysh policy through the
//	  agent's own hook, and rysh adds no approval-bypass flag.
//
// Both run through agentenv's scrub with their own KEEP names.
//
// T3-1 adds ##grok (Grok Build), ##kiro (kiro-cli), ##antigravity (agy) and
// ##acp, rysh's own client for any agent that speaks ACP (internal/acp, `rysh
// acp -- <command>`). None of them gets an approval-bypass flag from rysh, and
// the ones the rysh proxy cannot govern refuse to start under proxy strict.
// T3-1b (c) adds ##pi, ##muse and ##fx on the same terms.

func isSimpleAgent(kind string) bool {
	switch strings.TrimSpace(kind) {
	case nativeAgentOpenCode, nativeAgentCursor,
		nativeAgentGrok, nativeAgentKiro, nativeAgentAntigravity, nativeAgentACP,
		nativeAgentPi, nativeAgentMuse, nativeAgentFx:
		return true
	}
	return false
}

// simpleAgentResumeFlag is each CLI's documented "continue this directory's
// last conversation" flag; "" starts it again fresh (opencode, acp).
var simpleAgentResumeFlag = map[string]string{
	nativeAgentCursor: "--continue",
	// docs.x.ai/build/cli/reference: "-c, --continue  Continue the most recent
	// session for the current directory".
	nativeAgentGrok: "--continue",
	// kiro.dev/docs/reference/cli-commands: "--resume  Resume the previous
	// conversation from this directory".
	nativeAgentKiro: "--resume",
	// antigravity.google/docs/cli/reference: -c/--continue.
	nativeAgentAntigravity: "--continue",
	// T3-1b (c). pi-mono docs/cli.md and fx.sh/docs/using-fx/cli: -c/--continue
	// for this directory's latest session. Muse documents no resume flag (only
	// /resume --last inside a session), so a restore starts muse fresh.
	nativeAgentPi: "--continue",
	nativeAgentFx: "--continue",
}

// simpleAgentUngoverned are the kinds the rysh proxy cannot govern today
// (agentcli's proxy lines). Strict mode refuses to start them rather than
// start them and stop them later. Cursor keeps its SC-E1 behaviour: strict
// stops it once it is seen ungoverned.
//
// Grok, OpenCode, Pi and fx are governed when the operator has turned their
// adapter on ([proxy] adapters, T3-1 (a), OPENCODE-ADAPTER, ADAPTERS-REST): under
// strict they start only with it. adapted answers that, and nil means no adapter.
func simpleAgentUngoverned(kind string, adapted func(binary string) bool) bool {
	if cli := simpleAgentAdapterCLI(kind); cli != "" {
		return adapted == nil || !adapted(cli)
	}
	switch kind {
	case nativeAgentKiro, nativeAgentAntigravity, nativeAgentACP, nativeAgentMuse:
		return true
	}
	return false
}

// simpleAgentAdapterCLI is the [proxy] adapters name that governs kind, or ""
// when kind has no adapter.
func simpleAgentAdapterCLI(kind string) string {
	switch kind {
	case nativeAgentGrok, nativeAgentOpenCode, nativeAgentPi, nativeAgentFx:
		return simpleAgentBinary(kind)
	}
	return ""
}

// simpleAgentStrictRefusal is the refusal for an ungoverned kind under strict.
func simpleAgentStrictRefusal(kind string) string {
	if cli := simpleAgentAdapterCLI(kind); cli != "" {
		return "proxy strict mode is on, and the rysh proxy governs ##" + kind + " only through its adapter: add " + cli + " to [proxy] adapters (rysh agents says why)"
	}
	return "proxy strict mode is on, and the rysh proxy cannot govern ##" + kind + " (rysh agents says why)"
}

// simpleAgentStrictBlock is why this workspace's strict mode refuses kind, or
// "" when it does not.
func (w *WorkspaceActor) simpleAgentStrictBlock(paneID, kind string) string {
	switch {
	case !w.proxyStrict():
		return ""
	case simpleAgentUngoverned(kind, w.cfg.Proxy.AdapterEnabled):
		return simpleAgentStrictRefusal(kind)
	case simpleAgentAdapterCLI(kind) != "":
		if why := w.proxyAdapterLogin(paneID, simpleAgentAdapterCLI(kind)); why != "" {
			return "proxy strict mode is on, and " + why
		}
	}
	return ""
}

// simpleAgentBinary is the executable each runs as (Cursor's installer also
// links the generic name "agent"; rysh always starts the specific one).
func simpleAgentBinary(kind string) string {
	switch kind {
	case nativeAgentCursor:
		return "cursor-agent"
	case nativeAgentGrok:
		return "grok"
	case nativeAgentKiro:
		return "kiro-cli" // a bare "kiro" launches Kiro IDE by default
	case nativeAgentAntigravity:
		return "agy"
	case nativeAgentACP:
		return "rysh acp"
	case nativeAgentPi:
		return "pi"
	case nativeAgentMuse:
		return "muse"
	case nativeAgentFx:
		return "fx"
	}
	return "opencode"
}

// simpleAgentArgsCheck refuses the rysh-owned flags these kinds do not support.
func simpleAgentArgsCheck(kind string, args []string) error {
	for _, a := range args {
		name := a
		if i := strings.IndexByte(a, '='); i > 0 {
			name = a[:i]
		}
		// --sandbox means rysh's sandbox under every ##<agent>, as it does for
		// ##claude; read as Cursor's own flag, a typed ##cursor --sandbox dev
		// would run unsandboxed without saying so.
		switch {
		case name == nativeAgentSandboxFlag, name == nativeAgentNoSandboxFlag,
			name == nativeAgentPromptFileFlag, name == nativeAgentResumeDirFlag,
			name == nativeAgentCwdFlag, nativeAgentIsFreshSessionFlag(a):
			return fmt.Errorf("%s is not supported for ##%s yet", name, kind)
		}
	}
	return nil
}

// acpLaunchArgs takes rysh's --sandbox <profile> and --no-sandbox off the
// front of ##acp's args (after an optional "new"), T3 (b1). From the agent's
// command on, every arg is the agent's; a rysh sandbox flag there is refused
// rather than passed on, so ##acp agy acp --sandbox box never runs agy
// unsandboxed while looking sandboxed.
func acpLaunchArgs(args []string) (rest []string, profile string, noSandbox bool, err error) {
	return simpleAgentLaunchArgs(nativeAgentACP, args)
}

// simpleAgentSandboxable are the simple kinds that take rysh's --sandbox.
func simpleAgentSandboxable(kind string) bool {
	return kind == nativeAgentACP || simpleAgentHookGoverned(kind)
}

// simpleAgentHookGoverned are the kinds whose sandboxed pane rysh governs
// through the agent's own shell hook (CURSOR-GOV, KIRO-GOV): their model
// calls go to their own services and are never metered.
func simpleAgentHookGoverned(kind string) bool {
	return kind == nativeAgentCursor || kind == nativeAgentKiro
}

// simpleAgentLaunchArgs is acpLaunchArgs for any sandboxable kind: ##cursor
// --sandbox <profile> [cursor's args] (CURSOR-GOV).
func simpleAgentLaunchArgs(kind string, args []string) (rest []string, profile string, noSandbox bool, err error) {
	i := 0
	if len(args) > 0 && strings.TrimSpace(args[0]) == "new" {
		rest = append(rest, args[0])
		i = 1
	}
	var lead []string
flags:
	for ; i < len(args); i++ {
		a := strings.TrimSpace(args[i])
		switch {
		case a == nativeAgentNoSandboxFlag:
			noSandbox = true
		case a == nativeAgentSandboxFlag:
			lead = append(lead, a)
			if i+1 < len(args) {
				i++
				lead = append(lead, args[i])
			}
		case strings.HasPrefix(a, nativeAgentSandboxFlag+"="):
			lead = append(lead, a)
		default:
			break flags
		}
	}
	if _, profile, err = nativeAgentStripSandbox(lead); err != nil {
		return nil, "", false, err
	}
	if profile != "" && noSandbox {
		return nil, "", false, fmt.Errorf("%s and %s contradict each other", nativeAgentSandboxFlag, nativeAgentNoSandboxFlag)
	}
	rest = append(rest, args[i:]...)
	if err := simpleAgentArgsCheck(kind, rest); err != nil {
		return nil, "", false, err
	}
	return rest, profile, noSandbox, nil
}

// acpBusDataDirFlag is SandboxedTypedLine's --bus-data-dir for the inner
// exec-clean of a sandboxed ##acp (design 101 PM-3b).
func acpBusDataDirFlag(dir string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	return " --bus-data-dir " + shellQuoteAnyShell(agentenv.ShellSlashes(dir))
}

// simpleAgentCommand is the shell line for a launch or a resume.
func simpleAgentCommand(s nativeAgentSpec) string {
	kind := nativeAgentKind(s.Kind)
	sandboxed := strings.TrimSpace(s.Sandbox) != ""
	if sandboxed && !simpleAgentSandboxable(kind) {
		return nativeAgentNotStarted("##" + kind + " does not run in a rysh sandbox yet")
	}
	if sandboxed && simpleAgentHookGoverned(kind) {
		return governedSandboxedCommand(s)
	}
	cmd := simpleAgentBinary(kind)
	if kind == nativeAgentACP {
		// The agent's command is the user's args; rysh's own client runs it.
		if strings.TrimSpace(s.Args) == "" {
			return nativeAgentNotStarted("##acp needs the agent's command, e.g. ##acp kiro-cli acp")
		}
		bin := agentenv.Binary()
		if bin == "" {
			return nativeAgentNotStarted("##acp runs rysh's ACP client, and this rysh cannot find its own binary")
		}
		q := shellQuoteAnyShell(agentenv.ShellSlashes(bin))
		cmd = q + " acp --"
		if sandboxed {
			// T3 (b1): the client stays on the host and only the agent goes in
			// the sandbox. The inner exec-clean is in the client's argv, not a
			// shell line: it starts the agent sandboxed or exits 125, and has
			// no fallback that runs it unsandboxed.
			switch {
			case len(s.SecretEnv) > 0:
				return nativeAgentNotStarted("##pane secret-env is not passed into a sandbox; turn it off (##pane secret-env off) or start ##acp without --sandbox")
			case !filepath.IsAbs(strings.TrimSpace(s.Workspace)):
				return nativeAgentNotStarted("sandbox " + s.Sandbox + ": the pane's directory is unknown")
			case !filepath.IsAbs(strings.TrimSpace(s.SandboxRyshDir)):
				return nativeAgentNotStarted("sandbox " + s.Sandbox + ": the pane's rysh directory is unknown; re-run ##acp --sandbox " + s.Sandbox)
			}
			cmd += " " + q + " exec-clean --agent acp --sandbox " + shellQuoteAnyShell(s.Sandbox) +
				" --rysh-dir " + shellQuoteAnyShell(agentenv.ShellSlashes(strings.TrimSpace(s.SandboxRyshDir))) +
				" --workspace " + shellQuoteAnyShell(agentenv.ShellSlashes(strings.TrimSpace(s.Workspace))) +
				acpBusDataDirFlag(s.SandboxBusDataDir) + " --"
		}
	}
	if f := simpleAgentResumeFlag[kind]; s.Resume && f != "" {
		cmd += " " + f
	}
	var flags []string
	if oc := s.OpenCode; kind == nativeAgentOpenCode && oc.Handoff != "" {
		// N3-CX: exec-clean starts the private server in this pane and adds
		// --server; the session is the one rysh chose.
		cmd += " --session " + shellQuoteAnyShell(oc.Session)
		flags = []string{"--opencode-server", oc.Handoff}
	}
	if a := nativeAgentArgs(kind, withMode(kind, s.Mode, s.Args)); a != "" {
		cmd += " " + a
	}
	cmd = agentenv.TypedLineSecret(agentenv.Kind(kind), nativeAgentDirStop(s.Cwd), cmd, s.SecretEnv, s.SecretDir, flags...)
	if dir := strings.TrimSpace(s.Cwd); dir != "" {
		cmd = nativeAgentInDir(dir, kind, cmd)
	}
	return cmd
}

// simpleAgentResumeLine is the restore-sweep line for one of these panes.
func simpleAgentResumeLine(p ansaPane, kind string, pol nativeSandboxPolicy) string {
	// T3 (b1): a sandboxed ##acp comes back sandboxed, as ##claude does
	// (design 066); an unstamped one gets the default profile only where the
	// workspace requires a sandbox.
	sbx := strings.TrimSpace(p.meta(metaAgentSandbox))
	sbxDir := strings.TrimSpace(p.meta(metaAgentSandboxDir))
	if simpleAgentSandboxable(kind) && sbx == "" && pol.Err == nil && pol.Settings.Required && pol.Settings.Default != "" {
		sbx, sbxDir = pol.Settings.Default, pol.RyshDir
	}
	switch {
	case sbx != "" && !simpleAgentSandboxable(kind):
		return nativeAgentNotStarted("this ##" + kind + " pane was stamped sandboxed, and ##" + kind + " does not run in a rysh sandbox yet")
	case sbx == "" && pol.Err != nil:
		return nativeAgentNotStarted("cannot read this workspace's sandbox settings: " + pol.Err.Error())
	case sbx == "" && pol.Settings.Required && simpleAgentSandboxable(kind):
		return nativeAgentNotStarted("this workspace requires a sandbox and names no default profile; restart the agent with ##" + kind + " --sandbox <profile>")
	case sbx == "" && pol.Settings.Required:
		return nativeAgentNotStarted("this workspace requires a sandbox, and ##" + kind + " does not run in a rysh sandbox yet")
	case pol.ProxyStrict && simpleAgentUngoverned(kind, pol.ProxyAdapted):
		return nativeAgentNotStarted(simpleAgentStrictRefusal(kind))
	case pol.ProxyStrict && kind == nativeAgentOpenCode:
		// Before the login case, which OpenCode also matches: its adapter
		// keeps no login file, so that case could only hide this one.
		if why := openCodeProjectBlock(nativeAgentResumeCwd(p)); why != "" {
			return nativeAgentNotStarted(why)
		}
	case pol.ProxyStrict && simpleAgentAdapterCLI(kind) != "" && pol.ProxyAdapterLogin != nil:
		if why := pol.ProxyAdapterLogin(p.ID, simpleAgentAdapterCLI(kind)); why != "" {
			return nativeAgentNotStarted("proxy strict mode is on, and " + why)
		}
	}
	spec := nativeAgentSpec{
		Kind:   kind,
		Args:   ansaPaneAgentArgs(p),
		Cwd:    nativeAgentResumeCwd(p),
		Resume: true,
		Mode:   agentModeFromMeta(p.meta),
	}
	if sbx != "" {
		spec.Sandbox, spec.SandboxRyshDir = sbx, sbxDir
		spec.SandboxBusDataDir, spec.Workspace = pol.BusDataDir, nativeAgentResumeCwd(p)
	}
	if names := agentSecretNames(p.meta); len(names) > 0 {
		// The resume loop stages the files (stageAgentSecrets) before it types.
		dir, err := agentPaneSecretDir(p.ID)
		if err != nil {
			return nativeAgentNotStarted("this pane asks for a key (##pane secret-env) and has no secret dir: " + err.Error())
		}
		spec.SecretEnv, spec.SecretDir = names, dir
	}
	return nativeAgentCommand(spec)
}

// handleSimpleAgentCommand is `##opencode [new] [args]` and `##cursor [new] [args]`.
func (w *WorkspaceActor) handleSimpleAgentCommand(out *strings.Builder, paneID, kind string, args []string) error {
	refuse := func(format string, a ...any) error {
		msg := fmt.Sprintf(format, a...)
		fmt.Fprintf(out, "##%s: %s\n  nothing was started and nothing was changed\n", kind, msg)
		return fmt.Errorf("##%s: %s", kind, msg)
	}
	profileFlag, noSandbox := "", false
	if simpleAgentSandboxable(kind) {
		var err error
		if args, profileFlag, noSandbox, err = simpleAgentLaunchArgs(kind, args); err != nil {
			return refuse("%v", err)
		}
		// A profile that does not resolve is refused before the pane is looked at.
		if profileFlag != "" {
			if _, err := sandbox.Resolve(w.cfg.RyshDir, profileFlag); err != nil {
				return refuse("%v", err)
			}
		}
	}
	if err := simpleAgentArgsCheck(kind, args); err != nil {
		return refuse("%v", err)
	}
	if why := w.simpleAgentStrictBlock(paneID, kind); why != "" {
		return refuse("%s", why)
	}
	fresh := len(args) > 0 && strings.TrimSpace(args[0]) == "new"
	if fresh {
		args = args[1:]
	}
	extraArgs := strings.TrimSpace(strings.Join(args, " "))
	if kind == nativeAgentACP && extraArgs == "" {
		return refuse("##acp needs the agent's command, e.g. ##acp kiro-cli acp, ##acp grok agent stdio or ##acp agy acp")
	}
	// MODE-CAP: what the workspace and the org refuse is refused before the
	// pane is probed; a sandboxed parent after it.
	set, setErr := w.agentSandboxSettings()
	if setErr != nil {
		return refuse("cannot read this workspace's sandbox settings: %v", setErr)
	}
	required := func() error {
		if set.Required && !simpleAgentSandboxable(kind) {
			return refuse("this workspace requires a sandbox (%s), and ##%s does not run in a rysh sandbox yet", set.RequiredReason(), kind)
		}
		if noSandbox {
			if _, err := resolveNativeAgentSandbox("", true, "", set, nil); err != nil {
				return refuse("%v", err)
			}
		}
		return nil
	}
	if err := required(); err != nil {
		return err
	}
	if prog := w.nativeAgentForeground(paneID); prog != "" {
		fmt.Fprintf(out, "##%s: this pane is already running %q — exit it first, or open a new pane\n", kind, prog)
		return fmt.Errorf("##%s: pane is running %s", kind, prog)
	}
	parent := nativeAgentParent(w.cliFrom, paneID)
	parentMeta, pmErr := w.nativeAgentParentMeta(parent)
	if pmErr != nil {
		return refuse("%v", pmErr)
	}
	set = parentSandboxFold(set, parent, parentMeta)
	if err := required(); err != nil {
		return err
	}
	snap := w.paneSnapshotByID(paneID)
	cwd, cwdSource := nativeAgentCwd(snap)
	if kind == nativeAgentOpenCode && w.proxyStrict() {
		if why := openCodeProjectBlock(cwd); why != "" {
			return refuse("%s", why)
		}
	}
	sbxProfile := ""
	if simpleAgentSandboxable(kind) {
		// T3 (b1): the same precedence as ##claude: --no-sandbox, --sandbox,
		// this pane's sticky stamp, the workspace default.
		sticky := ""
		if snap != nil && snap.Meta != nil && strings.TrimSpace(snap.Meta[metaAgentKind]) == kind {
			sticky = strings.TrimSpace(snap.Meta[metaAgentSandbox])
		}
		p, err := resolveNativeAgentSandbox(profileFlag, noSandbox, sticky, set, setErr)
		if err != nil {
			return refuse("%v", err)
		}
		if p != "" {
			if err := w.checkNativeAgentSandbox(kind, p, cwd, false, false); err != nil {
				return refuse("%v", err)
			}
			if simpleAgentHookGoverned(kind) {
				if err := governedSandboxCheck(kind, w.cfg.RyshDir, p); err != nil {
					return refuse("%v", err)
				}
			}
		}
		sbxProfile = p
	}
	// The same kind ran here before: cursor continues its conversation.
	resume := !fresh && snap != nil && snap.Meta != nil && strings.TrimSpace(snap.Meta[metaAgentKind]) == kind
	snapMeta := func(k string) string {
		if snap == nil || snap.Meta == nil {
			return ""
		}
		return snap.Meta[k]
	}
	secretNames := agentSecretNames(snapMeta)
	if sbxProfile != "" && len(secretNames) > 0 {
		return refuse("##pane secret-env is not passed into a sandbox; turn it off (##pane secret-env off) or start ##%s without --sandbox", kind)
	}
	secretDir, err := w.stageAgentSecrets(paneID, kind, secretNames)
	if err != nil {
		return refuse("##pane secret-env: %v", err)
	}
	var oc openCodeLaunch
	if kind == nativeAgentOpenCode {
		oc = prepareOpenCodeLaunch(w.cfg.RyshDir, paneID, extraArgs)
	}
	spec := nativeAgentSpec{Kind: kind, Args: extraArgs, Resume: resume, Mode: agentModeFromMeta(snapMeta), SecretEnv: secretNames, SecretDir: secretDir, OpenCode: oc}
	if sbxProfile != "" {
		spec.Sandbox, spec.SandboxRyshDir, spec.Workspace = sbxProfile, w.cfg.RyshDir, cwd
		spec.SandboxBusDataDir = w.sandboxBusDataDir()
	}
	command := nativeAgentCommand(spec)
	w.stampNativeAgentMeta(paneID, kind, cwd, extraArgs, "", fresh, "")
	if simpleAgentSandboxable(kind) {
		// Stamped every launch, so --no-sandbox also clears an old stamp.
		for _, kv := range nativeAgentSandboxMeta(sbxProfile, w.cfg.RyshDir) {
			_ = sendPaneMetaAsDaemon(w.pub, paneID, kv[0], kv[1])
		}
	}
	for _, kv := range oc.Meta {
		_ = sendPaneMetaAsDaemon(w.pub, paneID, kv[0], kv[1]) // reserved: granted
	}
	if kind == nativeAgentACP {
		// ACP-ANY: a typed ##acp runs no profile; runACPProfile stamps its own.
		for _, kv := range acpProfileMeta("") {
			_ = sendPaneMetaAsDaemon(w.pub, paneID, kv[0], kv[1])
		}
	}
	if err := w.sendPaneExec(paneID, command); err != nil {
		fmt.Fprintf(out, "##%s: could not start it in this pane: %v\n", kind, err)
		return fmt.Errorf("##%s: %v", kind, err)
	}
	if oc.Handoff != "" {
		pub := w.pub
		go func() {
			meta, err := adoptOpenCodeHandoff(paneID, oc.Handoff, oc.Session, openCodeHandoffTimeout)
			if err != nil {
				slog.Info("opencode: mid-turn delivery off for this pane", "pane", paneID, "err", err)
				return
			}
			for _, kv := range meta {
				_ = sendPaneMetaAsDaemon(pub, paneID, kv[0], kv[1]) // reserved: granted
			}
		}()
	}
	verb := "starting"
	if resume && simpleAgentResumeFlag[kind] != "" {
		verb = "continuing"
	}
	fmt.Fprintf(out, "\n[rysh] %s %s in this pane — rysh will bring it back after a session restart\n", verb, kind)
	if cwd != "" {
		fmt.Fprintf(out, "  directory  : %s%s\n", cwd, nativeAgentCwdNote(cwdSource))
	}
	switch {
	case sbxProfile != "" && simpleAgentHookGoverned(kind):
		fmt.Fprintf(out, "  sandbox    : %s — it writes only to %s; see docs/sandbox.md for what it does not cover\n", sbxProfile, cwd)
		fmt.Fprintf(out, "  policy     : every shell command passes the rysh policy first (bash.deny refuses, approval.always_gate asks, hooks.yaml pre-tool runs); a ##policy reload reaches it at its next start\n")
	case sbxProfile != "":
		fmt.Fprintf(out, "  sandbox    : %s — only the agent runs in it (rysh's ACP client stays on the host); it writes only to %s; see docs/sandbox.md for what it does not cover\n", sbxProfile, cwd)
	case simpleAgentHookGoverned(kind):
		fmt.Fprintf(out, "  policy     : not checked — rysh sees none of its commands; ##%s --sandbox <profile> runs them past the rysh policy\n", kind)
	}
	switch kind {
	case nativeAgentCursor:
		fmt.Fprintf(out, "  metering   : model calls not metered — cursor-agent sends them to Cursor, not through the rysh proxy\n")
	case nativeAgentKiro:
		fmt.Fprintf(out, "  metering   : model calls not metered — kiro-cli sends them to Kiro, not through the rysh proxy\n")
	}
	fmt.Fprintf(out, "  approvals  : %s\n", nativeAgentApprovalNoteFor(kind, extraArgs, sbxProfile != ""))
	for _, a := range agentcli.Agents() {
		if a.Kind == kind {
			fmt.Fprintf(out, "  proxy      : %s\n", a.Proxy)
		}
	}
	if kind == nativeAgentACP {
		fmt.Fprintf(out, "  proxy      : rysh cannot tell which provider an ACP agent calls, so the proxy does not govern it (strict mode refuses ##acp)\n")
		fmt.Fprintf(out, "  auth       : the agent's own sign-in; if it asks, type /auth <method> in the pane\n")
		fmt.Fprintf(out, "  keys       : none pass from the shell; give one by name with ##pane secret-env\n")
	} else {
		fmt.Fprintf(out, "  auth       : rysh agents shows whether %s is logged in\n", simpleAgentBinary(kind))
	}
	if kind == nativeAgentOpenCode {
		fmt.Fprintf(out, "  mid-turn   : %s\n", oc.Note)
		fmt.Fprintf(out, "  restore    : after a restart opencode starts again in this directory, without mid-turn delivery; run ##opencode to turn it back on\n")
	}
	return nil
}

// governedSandboxedCommand is the line for a governed ##cursor or ##kiro
// (CURSOR-GOV, KIRO-GOV): the agent under exec-clean --sandbox, which writes
// the sandbox home's hook (.cursor/hooks.json, .kiro/hooks/rysh-gate.json) so
// every shell command passes the rysh policy first. The agent's approvals
// stay on: rysh adds no bypass flag (one the user typed stays).
func governedSandboxedCommand(s nativeAgentSpec) string {
	kind := nativeAgentKind(s.Kind)
	switch {
	case len(s.SecretEnv) > 0:
		return nativeAgentNotStarted("##pane secret-env is not passed into a sandbox; turn it off (##pane secret-env off) or start ##" + kind + " without --sandbox")
	case !filepath.IsAbs(strings.TrimSpace(s.Workspace)):
		return nativeAgentNotStarted("sandbox " + s.Sandbox + ": the pane's directory is unknown")
	case !filepath.IsAbs(strings.TrimSpace(s.SandboxRyshDir)):
		return nativeAgentNotStarted("sandbox " + s.Sandbox + ": the pane's rysh directory is unknown; re-run ##" + kind + " --sandbox " + s.Sandbox)
	}
	cmd := simpleAgentBinary(kind)
	if s.Resume {
		cmd += " " + simpleAgentResumeFlag[kind]
	}
	if a := strings.Join(strings.Fields(withMode(kind, s.Mode, s.Args)), " "); a != "" {
		cmd += " " + a
	}
	cmd = nativeAgentSandboxed(s, cmd)
	if dir := strings.TrimSpace(s.Cwd); dir != "" {
		cmd = nativeAgentInDir(dir, kind, cmd)
	}
	return cmd
}

// governedSandboxCheck refuses, before anything starts, a profile whose
// backend cannot hold the agent's hook file read-only (only macOS can, today).
func governedSandboxCheck(kind, ryshDir, profile string) error {
	prof, err := sandbox.Resolve(ryshDir, profile)
	if err != nil {
		return err
	}
	// auto is settled by exec-clean, which refuses any backend but macos.
	if prof.Backend == sandbox.BackendContainer || prof.Backend == sandbox.BackendBwrap {
		return fmt.Errorf("sandbox %s: a governed ##%s needs a profile with backend: macos for now (this one is %s)", profile, kind, prof.Backend)
	}
	return nil
}
