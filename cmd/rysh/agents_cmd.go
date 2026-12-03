// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"io"

	"github.com/rysh-ai/rysh-cli-code/internal/agentcli"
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
