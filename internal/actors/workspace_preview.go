// SPDX-License-Identifier: Apache-2.0

package actors

// ##preview [port] (PREVIEW a, sprint 0.2.26): open a pane's dev server in
// that pane's own browser, web mode at http://127.0.0.1:<port>. The same pane,
// not a new one: a pane browser's egress proxy lets it reach only the
// loopback ports its own pane's processes listen on (browser_egress.go,
// behind_egress.go), so the page loads and nothing else on loopback does.
//
// The ports are the pane's own (paneports: sockets of its process tree). One
// port: open it. Several: list them and open none. None: say so. A port the
// pane does not own, one not on loopback, or one of the session's own
// listeners (web door, lan door, gateway, MCP: ownports) is refused. No
// forward is opened and no forward link reaches the pane (ledger 1296).

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/browserinstance"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/ownports"
	"github.com/rysh-ai/rysh-cli-code/internal/paneports"
)

const previewUsage = "##preview [port]   open this pane's dev server (a port it listens on) in its browser"

// previewProfile is the browser profile a preview of port opens in, apart
// from the profile a user signs in to sites with. One per port: cookies are
// per host, not per port, so a shared profile would give every 127.0.0.1 dev
// server one jar (security-lead 15452 LOW-1).
func previewProfile(port int) string { return "preview-" + strconv.Itoa(port) }

// paneListeners lists the TCP listeners paneID's process tree holds.
func (w *WorkspaceActor) paneListeners(paneID string) ([]paneports.Listener, error) {
	if w.previewListeners != nil {
		return w.previewListeners(paneID)
	}
	if w.pub == nil {
		return nil, fmt.Errorf("no pane bus")
	}
	res, err := w.pub.Request(msg.T("pane", paneID, "inbox"), &msg.MsgGetPaneSnapshot{}, time.Second)
	if err != nil {
		return nil, fmt.Errorf("pane %s did not answer: %w", paneID, err)
	}
	reply, ok := res.(*msg.MsgPaneSnapshotReply)
	if !ok || reply.Snapshot.ShellPID <= 0 {
		return nil, fmt.Errorf("pane %s has no shell process to scan", paneID)
	}
	return paneports.DefaultTools().Scan(map[string]int{paneID: reply.Snapshot.ShellPID})
}

func (w *WorkspaceActor) handlePreview(out *strings.Builder, paneID string, args []string) {
	want := 0
	if len(args) > 1 {
		ryshWriter(out).UsageLine(previewUsage)
		w.failRyshUsage("usage: %s", previewUsage)
		return
	}
	if len(args) == 1 {
		p, err := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(args[0]), ":"))
		if err != nil || p < 1 || p > 65535 {
			ryshWriter(out).UsageLine(previewUsage)
			w.failRyshUsage("##preview: %q is not a port", args[0])
			return
		}
		want = p
		if ownports.Has(want) {
			fmt.Fprintf(out, "\n[rysh] port %d is one of rysh's own listeners (web door, lan door, gateway or MCP), not a dev server: not opened\n", want)
			w.failRysh("preview: port %d is rysh's own listener", want)
			return
		}
	}
	ls, err := w.paneListeners(paneID)
	if err != nil {
		fmt.Fprintf(out, "\n[rysh] preview: %v\n", err)
		w.failRysh("preview: %v", err)
		return
	}
	var mine []paneports.Listener
	for _, l := range ls {
		if l.Pane == paneID {
			mine = append(mine, l)
		}
	}

	if want > 0 {
		for _, l := range mine {
			if l.Port != want {
				continue
			}
			if !l.Loopback() {
				fmt.Fprintf(out, "\n[rysh] port %d is bound to %s, not loopback, so this pane's browser cannot open it at 127.0.0.1: not opened\n", want, l.Addr)
				w.failRysh("preview: port %d is not on loopback", want)
				return
			}
			w.openPreview(out, paneID, l)
			return
		}
		fmt.Fprintf(out, "\n[rysh] this pane does not listen on port %d (only its own processes' ports open): not opened\n", want)
		w.failRysh("preview: this pane does not listen on port %d", want)
		return
	}

	var open []paneports.Listener
	for _, l := range mine {
		if l.Loopback() && !ownports.Has(l.Port) {
			open = append(open, l)
		}
	}
	switch len(open) {
	case 0:
		fmt.Fprintf(out, "\n[rysh] no port to preview: no process in this pane listens on a loopback port (start the dev server here, then ##preview)\n")
	case 1:
		w.openPreview(out, paneID, open[0])
	default:
		fmt.Fprintf(out, "\n[rysh] this pane listens on %d ports; pick one with ##preview <port>:\n", len(open))
		for _, l := range open {
			fmt.Fprintf(out, "[rysh]   %-5d %-12s pid %d\n", l.Port, l.Command, l.PID)
		}
	}
}

// openPreview turns on web mode in paneID at the listener's loopback URL on
// the port's preview profile. It sends no navigate: the browser serving the
// pane right now may still be on the profile that holds the user's sessions
// (the app rebinds async; a headless executor on another profile is retired
// by the pane, applyEnableMode), so the page loads only through the rebind
// onto the preview profile (security-lead 15452 MED-1).
func (w *WorkspaceActor) openPreview(out *strings.Builder, paneID string, l paneports.Listener) {
	url := "http://127.0.0.1:" + strconv.Itoa(l.Port)
	profile := browserinstance.SanitizeProfile(previewProfile(l.Port))
	if _, err := browserinstance.EnsureProfile(w.browserWorkDir(), profile); err != nil {
		fmt.Fprintf(out, "\n[rysh] preview: browser profile %q: %v\n", profile, err)
		w.failRysh("preview: browser profile %q: %v", profile, err)
		return
	}
	_ = w.pub.Send(msg.T("pane", paneID, "inbox"),
		&msg.MsgPaneEnableMode{PaneID: paneID, Mode: "web", WebProfile: profile, WebURL: url})
	fmt.Fprintf(out, "\n[rysh] preview: %s (%s, pid %d) in this pane's browser\n", url, l.Command, l.PID)
	if !w.hasRichRenderer() {
		out.WriteString("  no browser-capable client is attached, so this pane shows the binding, not the page\n")
		out.WriteString("  to see the page: attach the desktop app, or open it in a browser on this machine\n")
	}
}
