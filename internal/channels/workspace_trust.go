// SPDX-License-Identifier: Apache-2.0

package channels

import (
	"log/slog"
	"sync/atomic"
)

// workspaceUntrusted mirrors config.Config.WorkspaceUntrusted (WT-3,
// security-lead ledger 326): while the project's config files are not trusted
// on this machine, nothing they name is executed — no signal sidecar_cmd, no
// channel plugin exec. The daemon sets it at start and on ##workspace trust.
var workspaceUntrusted atomic.Bool

// SetWorkspaceUntrusted records whether the workspace is untrusted.
func SetWorkspaceUntrusted(untrusted bool) { workspaceUntrusted.Store(untrusted) }

// WorkspaceUntrusted reports whether project-named commands must not run.
func WorkspaceUntrusted() bool {
	if workspaceUntrusted.Load() {
		return true
	}
	if fn := trustCheck.Load(); fn != nil {
		if ok, why := (*fn)(); !ok {
			slog.Warn("channels: the workspace's config changed since it was trusted; not starting a project-named command", "why", why)
			return true
		}
	}
	return false
}

// UntrustedRefusal is the error text instead of running a project-named command.
const UntrustedRefusal = "not started: this workspace is not trusted on this machine; review it and run: ##workspace trust"

// trustCheck re-checks the workspace's trust right before a project-named
// command runs (WT-6): a pull after trust must not ride on it.
var trustCheck atomic.Pointer[func() (bool, string)]

// SetTrustCheck installs the re-check (nil removes it).
func SetTrustCheck(fn func() (bool, string)) {
	if fn == nil {
		trustCheck.Store(nil)
		return
	}
	trustCheck.Store(&fn)
}
