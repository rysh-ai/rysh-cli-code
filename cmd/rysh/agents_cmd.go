// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"io"

	"github.com/rysh-ai/rysh-cli-code/internal/actors"
	"github.com/rysh-ai/rysh-cli-code/internal/agentcli"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// runAgentsCmd is `rysh agents` (SC-E1, T3-1): the agent CLIs rysh runs as
// panes, whether each is installed and logged in, and how the governance proxy
// covers it. Fixed wording and names only: no CLI output, no values.
func runAgentsCmd(ctx context.Context, w io.Writer, d agentcli.Deps) {
	for _, a := range agentcli.Agents() {
		r := agentcli.Check(ctx, a.Kind, d)
		fmt.Fprintf(w, "%-12s %-13s %s\n", a.Kind, string(r.Status), a.Name)
		if r.Detail != "" {
			fmt.Fprintf(w, "             auth : %s\n", r.Detail)
		}
		fmt.Fprintf(w, "             proxy: %s\n", a.Proxy)
	}
}

// runACPProfileRows is the ACP-ANY part of rysh agents (design 136): every ACP
// profile, built-in and from this workspace's .rysh/agents.yaml, with whether
// its command is found and, for the file's, whether the workspace is trusted.
func runACPProfileRows(w io.Writer, cfg config.Config, d agentcli.Deps) {
	file, err := agentcli.LoadACPProfiles(cfg.RyshDir, actors.RyshACPProfileReserved)
	fmt.Fprintf(w, "\nACP profiles: ##<name> runs ##acp <command> <args>\n")
	if err != nil {
		fmt.Fprintf(w, "  %v\n", err)
	}
	ps := agentcli.MergeACPProfiles(agentcli.BuiltinACPProfiles(), file)
	for _, r := range agentcli.ACPProfileRows(ps, d.LookPath, !cfg.WorkspaceUntrusted) {
		fmt.Fprintln(w, r)
	}
}
