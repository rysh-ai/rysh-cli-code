// SPDX-License-Identifier: Apache-2.0

package actors

// ##rysh web devices — the owner's view of the web UI's devices (design 119
// S1): list, approve a pending device with the code it shows, revoke one, or
// revoke every device and rotate the signing key.

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/web"
)

// syncWebRemoteRules gives the running web server the policy's remote rules.
// A broken policy resolves to the strictest rules (policy.RemoteRules).
func (w *WorkspaceActor) syncWebRemoteRules() {
	if w.webServer == nil || w.policy == nil {
		return
	}
	r := w.policy.RemoteRules()
	w.webServer.SetRemoteRules(web.RemoteRules{RequireDeviceApproval: r.RequireDeviceApproval, MaxScope: r.MaxScope, LAN: r.LANAllowed()})
	// Design 120 S2: browser.port_forward (a broken policy forwards nothing).
	w.webServer.SetPortForward(w.policy.BrowserRules().PortForward)
}

// webDeviceAdmin is the device commands for this session's login: through the
// running server when there is one (so a revoke closes its sockets at once),
// else on the registry file directly (another daemon serving the same login
// closes its sockets within a second).
func (w *WorkspaceActor) webDeviceAdmin() *web.DeviceAdmin {
	if w.webServer != nil {
		return w.webServer.DeviceAdmin()
	}
	max := []string{"view", "control", "files", "browser", "ports", "admin"}
	if w.policy != nil {
		max = w.policy.RemoteRules().MaxScope
	}
	return web.NewDeviceAdmin(w.credentialsRef(), max)
}

func (w *WorkspaceActor) handleWebDevices(out io.Writer, args []string) {
	admin := w.webDeviceAdmin()
	sub := ""
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "", "list", "ls":
		w.listWebDevices(out, admin)
	case "approve":
		if len(args) < 3 {
			writeWebUsage(out)
			w.failRyshUsage("##rysh web devices approve needs <id> <code>")
			return
		}
		var scopes []string
		if len(args) > 3 {
			for _, s := range strings.Split(strings.Join(args[3:], ","), ",") {
				if s = strings.TrimSpace(s); s != "" {
					scopes = append(scopes, s)
				}
			}
		}
		dev, err := admin.Approve(args[1], args[2], scopes)
		if err != nil {
			fmt.Fprintf(out, "\n[rysh] device %s not approved: %v\n", args[1], err)
			w.failRysh("approve %s: %v", args[1], err)
			return
		}
		fmt.Fprintf(out, "\n[rysh] device %s (%s) approved: %s\n", dev.ID, dev.Name, strings.Join(dev.Scopes, ","))
	case "revoke":
		if len(args) < 2 {
			writeWebUsage(out)
			w.failRyshUsage("##rysh web devices revoke needs <id> or --all")
			return
		}
		if args[1] == "--all" || args[1] == "all" {
			n, err := admin.RevokeAll()
			if err != nil {
				fmt.Fprintf(out, "\n[rysh] revoke --all failed: %v\n", err)
				w.failRysh("revoke --all: %v", err)
				return
			}
			fmt.Fprintf(out, "\n[rysh] revoked %d device(s) and rotated the signing key: every browser signs in again\n", n)
			return
		}
		dev, err := admin.Revoke(args[1])
		if err != nil {
			fmt.Fprintf(out, "\n[rysh] device %s not revoked: %v\n", args[1], err)
			w.failRysh("revoke %s: %v", args[1], err)
			return
		}
		fmt.Fprintf(out, "\n[rysh] device %s (%s) revoked; its open connections are closed\n", dev.ID, dev.Name)
	default:
		writeWebUsage(out)
		w.failRyshUsage("unknown ##rysh web devices subcommand")
	}
}

func (w *WorkspaceActor) listWebDevices(out io.Writer, admin *web.DeviceAdmin) {
	rows, err := admin.List()
	if err != nil {
		fmt.Fprintf(out, "\n[rysh] devices: %v\n", err)
		w.failRysh("devices: %v", err)
		return
	}
	fmt.Fprintf(out, "\n[rysh] web devices (%s)\n", admin.Path())
	if len(rows) == 0 {
		fmt.Fprintf(out, "[rysh]   none — a browser that signs in shows up here, pending\n")
	}
	now := time.Now()
	for _, d := range rows {
		state := ""
		switch {
		case d.Revoked():
			state = "revoked " + d.RevokedAt.UTC().Format(time.RFC3339)
		case d.Approved():
			state = "approved: " + strings.Join(d.Scopes, ",") + ", last seen " + d.LastSeen.UTC().Format(time.RFC3339)
		case now.After(d.CodeExpires):
			state = "pending, code expired (sign in again for a new one)"
		default:
			state = "PENDING, code valid until " + d.CodeExpires.UTC().Format(time.RFC3339) + " — ##rysh web devices approve " + d.ID + " <code>"
		}
		fmt.Fprintf(out, "[rysh]   %s  %-24s %-8s %s\n", d.ID, d.Name, d.Route, state)
	}
	if n, last := admin.AuditHealth(); n > 0 {
		fmt.Fprintf(out, "[rysh] WARNING: %d audit write(s) failed; last: %s\n", n, last)
	}
}
