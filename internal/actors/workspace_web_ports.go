// SPDX-License-Identifier: Apache-2.0

package actors

// ##rysh web ports — the session's local ports (design 120 S2): list the TCP
// listeners the panes own and their forwards, or close a forward. The pane
// never opens one (security-lead ledger 1296): a forward's one-time link
// carries the ticket that buys its cookie, so it must not reach pane output,
// and a forward is bound to the web device that opened it so its revoke
// closes it. A forward opens only through the web UI's POST /api/ports/forward
// by a device with the ports scope.

import (
	"fmt"
	"io"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/ownports"
)

// webPortRoots is the pane id -> shell pid source the web server scans from
// (web.Server.SetPortRoots): every pane in the workspace snapshot.
func (w *WorkspaceActor) webPortRoots() func() map[string]int {
	pub := w.pub
	return func() map[string]int {
		roots := map[string]int{}
		if pub == nil {
			return roots
		}
		reply, err := pub.Request(msg.T("ws", "snapshot"), &msg.MsgGetWorkspaceSnapshot{}, 2*time.Second)
		if err != nil {
			return roots
		}
		snap, ok := reply.(*msg.MsgWorkspaceSnapshotReply)
		if !ok {
			return roots
		}
		for p := range domain.PanesInWorkspace(&snap.Snapshot) {
			if p.ShellPID > 0 {
				roots[p.ID] = p.ShellPID
			}
		}
		return roots
	}
}

func (w *WorkspaceActor) handleWebPorts(out io.Writer, args []string) {
	if w.webServer == nil {
		fmt.Fprintf(out, "\n[rysh] the web UI is not running in this session; start it with ##rysh web start\n")
		w.failRysh("web ports: the web UI is not running")
		return
	}
	sub := ""
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "", "list", "ls":
		w.listWebPorts(out)
	case "forward":
		fmt.Fprintf(out, "\n[rysh] a forward opens only from the web UI, on the device that will use it (POST /api/ports/forward)\n")
		fmt.Fprintf(out, "[rysh] (it needs the ports scope and policy browser.port_forward; its one-time link never goes into a pane)\n")
		w.failRysh("ports forward: a forward opens only from the web UI on a ports-scope device")
	case "close":
		if len(args) < 2 {
			writeWebUsage(out)
			w.failRyshUsage("##rysh web ports close needs <id>")
			return
		}
		if err := w.webServer.CloseForward(args[1]); err != nil {
			fmt.Fprintf(out, "\n[rysh] forward %s not closed: %v\n", args[1], err)
			w.failRysh("ports close %s: %v", args[1], err)
			return
		}
		fmt.Fprintf(out, "\n[rysh] forward %s closed\n", args[1])
	default:
		writeWebUsage(out)
		w.failRyshUsage("unknown ##rysh web ports subcommand")
	}
}

func (w *WorkspaceActor) listWebPorts(out io.Writer) {
	list, err := w.webServer.Ports()
	if err != nil {
		fmt.Fprintf(out, "\n[rysh] ports: %v\n", err)
		w.failRysh("ports: %v", err)
		return
	}
	fmt.Fprintf(out, "\n[rysh] ports the panes listen on (forwarding %s by policy browser.port_forward)\n",
		map[bool]string{true: "allowed", false: "off"}[w.webServer.PortForwardAllowed()])
	if len(list) == 0 {
		fmt.Fprintf(out, "[rysh]   none — a dev server started in a pane shows up here\n")
	}
	for _, l := range list {
		note := ""
		switch {
		case ownports.Has(l.Port):
			note = "  (rysh's own listener: not forwardable)"
		case !l.Loopback():
			note = "  (not on loopback: not forwardable)"
		}
		fmt.Fprintf(out, "[rysh]   %-5d pane %-12s %-12s pid %-7d http://localhost:%d%s\n", l.Port, l.Pane, l.Command, l.PID, l.Port, note)
	}
	for _, f := range w.webServer.Forwards() {
		fmt.Fprintf(out, "[rysh]   forward %s: port %d on :%d since %s\n", f.ID, f.Port, f.ListenPort, f.Created.UTC().Format(time.RFC3339))
	}
}
