// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"log/slog"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

const workspaceTrustUsage = "usage: ##workspace trust [status]\n"

// handleWorkspaceTrustCommand implements ##workspace trust (WT-3,
// security-lead ledger 326): `trust` shows what this workspace's config files
// ask for and then trusts exactly that on this machine; `trust status` only
// shows whether they are trusted.
func (w *WorkspaceActor) handleWorkspaceTrustCommand(out *strings.Builder, args []string) error {
	sub := "trust"
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
	}
	switch sub {
	case "status":
		if untrusted, why := w.workspaceTrustNow(); untrusted {
			fmt.Fprintf(out, "workspace: NOT TRUSTED — %s\n", why)
			fmt.Fprint(out, "  off until then: the config's shell, commands, remote hosts, proxy upstreams, notify targets, web auto-start; cron, triggers, channel plugins, signal sidecars; policy.yaml auto_approve and bash.allow\n")
		} else {
			fmt.Fprint(out, "workspace: trusted on this machine\n")
		}
		lines, _ := config.WorkspaceTrustPreview(w.cfg.RyshDir, w.cfg.ConfigFile)
		for _, l := range lines {
			fmt.Fprintln(out, "  "+l)
		}
		return nil
	case "trust":
		lines, shown := config.WorkspaceTrustPreview(w.cfg.RyshDir, w.cfg.ConfigFile)
		fmt.Fprint(out, "workspace: trusting these files as they are now — what they ask for:\n")
		for _, l := range lines {
			fmt.Fprintln(out, "  "+l)
		}
		if err := config.TrustWorkspaceAs(w.cfg.RyshDir, w.cfg.ConfigFile, shown); err != nil {
			fmt.Fprintf(out, "workspace: not trusted: %v\n", err)
			return err
		}
		wasUntrusted := w.cfg.WorkspaceUntrusted
		w.cfg.WorkspaceUntrusted, w.cfg.WorkspaceTrustWhy = false, ""
		channels.SetWorkspaceUntrusted(false)
		w.policy = w.loadPolicy()
		w.syncPolicyGate()
		if w.triggers != nil {
			w.triggerRestoreListener()
		}
		fmt.Fprint(out, "workspace: trusted on this machine (kept in ~/.rysh, never in the project); any edit to these files needs a new ##workspace trust\n")
		if wasUntrusted {
			fmt.Fprint(out, "  policy, cron, triggers and channel plugins apply now; the config's shell, commands, hosts, proxy and web settings apply at the next daemon start\n")
		}
		return nil
	default:
		fmt.Fprint(out, workspaceTrustUsage)
		return fmt.Errorf("unknown ##workspace subcommand: %q", sub)
	}
}

// workspaceUntrustedNow is whether the workspace is untrusted now: at start,
// or because its config files changed since (WT-6 — a pull after the trust).
func (w *WorkspaceActor) workspaceUntrustedNow() bool {
	untrusted, why := w.workspaceTrustNow()
	if untrusted && !w.cfg.WorkspaceUntrusted {
		slog.Warn(config.UntrustedNotice(config.Config{WorkspaceUntrusted: true, WorkspaceTrustWhy: why}))
	}
	return untrusted
}

// workspaceTrustNow is workspaceUntrustedNow with the reason, and without the
// log line; ##workspace trust status shows it.
func (w *WorkspaceActor) workspaceTrustNow() (bool, string) {
	if w.cfg.WorkspaceUntrusted {
		return true, w.cfg.WorkspaceTrustWhy
	}
	if !w.cfg.WorkspaceTrustEnforced {
		return false, ""
	}
	if ok, why := config.WorkspaceTrust(w.cfg.RyshDir, w.cfg.ConfigFile); !ok {
		return true, why
	}
	return false, ""
}
