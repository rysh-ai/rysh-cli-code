// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"io"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// runPrivacyCmd is `rysh privacy` (SC-E9): local-only mode and every path that
// talks to a rysh server, on, off or blocked. Names and states only: no keys,
// no tokens, no URLs of rysh servers.
func runPrivacyCmd(cfg config.Config, w io.Writer) {
	on := localonly.Enabled()
	mode := "off"
	if on {
		mode = "on (nothing goes to a rysh server)"
	}
	fmt.Fprintf(w, "local-only mode: %s\n", mode)
	fmt.Fprintf(w, "  turn on with local_only: true under rysh: in rysh.config.yaml, or %s=1\n\n", localonly.EnvVar)
	fmt.Fprintln(w, "paths to a rysh server:")
	for _, p := range localonly.Paths {
		state := "when you use it"
		switch p.Name {
		case "activation":
			state = onOff(cfg.ActivationReport)
		case "upstream", "limits", "team-approvals", "peer":
			state = onOff(cfg.Upstream.Enabled)
		case "gateway":
			state = onOff(cfg.Upstream.Enabled && cfg.Upstream.Governance)
		case "crash-reports":
			state = onOff(crashReportsOn())
		}
		if on {
			state = "blocked"
		}
		fmt.Fprintf(w, "  %-15s %s (%s)\n", p.Name+":", state, p.What)
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "model calls go from this machine to: %s (the provider you chose; local-only mode does not change it)\n", cfg.APIURL)
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}
