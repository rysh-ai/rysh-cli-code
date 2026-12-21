// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/agentcli"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// ACP-ANY (design 136): ##<name> runs the ACP profile <name> through ##acp,
// so it has every ##acp check (org allow-list, strict, sandbox flags) and the
// same narrow ACP client. A profile from .rysh/agents.yaml also needs the
// workspace trusted when it starts (the file can change after the session
// loaded its config), and does not start while an org agent allow-list is in
// force (security-lead row 16126 MED-1: the list cannot name one profile yet).

// metaAgentProfile names the ACP profile a ##<name> pane runs.
const metaAgentProfile = "agent.profile"

// acpProfileReserved: a profile may not take a ## command's name, a built-in
// agent kind or acp.
func acpProfileReserved(name string) bool {
	if _, ok := lookupRyshCommand(name); ok || name == nativeAgentACP {
		return true
	}
	for _, a := range agentcli.Agents() {
		if a.Kind == name {
			return true
		}
	}
	return false
}

// RyshACPProfileReserved is acpProfileReserved for rysh agents.
func RyshACPProfileReserved(name string) bool { return acpProfileReserved(name) }

// acpProfiles are the embedded profiles with the workspace file's over them;
// a refused file gives none of its own and its error.
func (w *WorkspaceActor) acpProfiles() ([]agentcli.ACPProfile, error) {
	file, err := agentcli.LoadACPProfiles(w.cfg.RyshDir, acpProfileReserved)
	return agentcli.MergeACPProfiles(agentcli.BuiltinACPProfiles(), file), err
}

// runACPProfile runs ##<name> when <name> is an ACP profile; handled is false
// when it is none, so the caller says unknown command.
func (w *WorkspaceActor) runACPProfile(out *strings.Builder, paneID, name string, args []string) (handled bool, err error) {
	refuse := func(format string, a ...any) error {
		msg := fmt.Sprintf(format, a...)
		fmt.Fprintf(out, "##%s: %s\n  nothing was started and nothing was changed\n", name, msg)
		return fmt.Errorf("##%s: %s", name, msg)
	}
	profiles, ferr := w.acpProfiles()
	i := slices.IndexFunc(profiles, func(p agentcli.ACPProfile) bool { return p.Name == name })
	if i < 0 {
		if ferr != nil && slices.Contains(agentcli.ACPFileNames(w.cfg.RyshDir), name) {
			return true, refuse("%v", ferr)
		}
		return false, nil
	}
	p := profiles[i]
	if p.FromFile() {
		if why := w.acpFileProfileUntrusted(); why != "" {
			return true, refuse("workspace not trusted: %s, then run ##%s again (%s names the program it runs; %s)",
				config.WorkspaceTrustCommand, name, ".rysh/"+agentcli.ACPProfilesFile, why)
		}
		if w.acpOrgAgentList() {
			return true, refuse("the org policy lists the agents that may start (managed.agents.allowed), and it cannot name one workspace profile yet, so profiles from .rysh/%s do not start; the built-in profiles and ##acp follow that list", agentcli.ACPProfilesFile)
		}
	}
	if err := w.handleNativeAgentCommand(out, paneID, nativeAgentACP, acpProfileLaunchArgs(p, args)); err != nil {
		return true, err
	}
	if lead, _ := acpProfileLead(args); p.FromFile() && slices.Contains(lead, nativeAgentNoSandboxFlag) {
		// security-lead row 16128: a workspace program started past the
		// workspace's sandbox default leaves a line in the log.
		slog.Info("acp profile: started with --no-sandbox", "pane", paneID, "profile", name, "source", string(p.Source))
	}
	for _, kv := range acpProfileMeta(name) {
		_ = sendPaneMetaAsDaemon(w.pub, paneID, kv[0], kv[1])
	}
	return true, nil
}

// acpFileProfileUntrusted is why the workspace is not trusted now, or "".
func (w *WorkspaceActor) acpFileProfileUntrusted() string {
	if w.cfg.WorkspaceUntrusted {
		if w.cfg.WorkspaceTrustWhy != "" {
			return w.cfg.WorkspaceTrustWhy
		}
		return "not trusted when the session started"
	}
	if ok, why := config.WorkspaceTrust(w.cfg.RyshDir, w.cfg.ConfigFile); !ok {
		return why
	}
	return ""
}

// acpOrgAgentList: an org agent allow-list is in force, or the policy did not
// load (fail closed).
func (w *WorkspaceActor) acpOrgAgentList() bool {
	p := w.policy
	if p == nil {
		p = w.loadPolicy()
	}
	r := p.ManagedRules()
	return r.Err != nil || r.AgentsAllowed != nil
}

// acpProfileLaunchArgs are the ##acp args a profile runs as: rysh's own flags
// typed first (new, --sandbox <profile>, --no-sandbox) stay in front, then the
// profile's command and args, each shell-quoted (##acp puts its args on a
// shell line), then the rest of what was typed, as ##acp takes it.
func acpProfileLaunchArgs(p agentcli.ACPProfile, extra []string) []string {
	lead, rest := acpProfileLead(extra)
	for _, t := range p.Argv(nil) {
		lead = append(lead, shellQuoteAnyShell(t))
	}
	return append(lead, rest...)
}

// acpProfileLead splits what was typed after ##<name> into rysh's own leading
// flags (new, --sandbox <profile>, --no-sandbox) and the rest.
func acpProfileLead(extra []string) (lead, rest []string) {
	i := 0
	if len(extra) > 0 && strings.TrimSpace(extra[0]) == "new" {
		lead, i = append(lead, extra[0]), 1
	}
flags:
	for ; i < len(extra); i++ {
		a := strings.TrimSpace(extra[i])
		switch {
		case a == nativeAgentNoSandboxFlag, strings.HasPrefix(a, nativeAgentSandboxFlag+"="):
			lead = append(lead, extra[i])
		case a == nativeAgentSandboxFlag:
			lead = append(lead, extra[i])
			if i+1 < len(extra) {
				i++
				lead = append(lead, extra[i])
			}
		default:
			break flags
		}
	}
	return lead, extra[i:]
}

// acpProfileMeta is the agent.profile stamp of a launch ("" clears it).
func acpProfileMeta(name string) [][2]string {
	return [][2]string{{metaAgentProfile, name}}
}

// acpProfileHelp is the ##help line under ##acp naming every profile.
func (w *WorkspaceActor) acpProfileHelp() string {
	profiles, err := w.acpProfiles()
	names := make([]string, 0, len(profiles))
	for _, p := range profiles {
		names = append(names, "##"+p.Name)
	}
	line := "                               profiles (rysh agents): " + strings.Join(names, ", ") + "\n"
	if err != nil {
		line += "                               .rysh/" + agentcli.ACPProfilesFile + " is refused: rysh agents says why\n"
	}
	return line
}
