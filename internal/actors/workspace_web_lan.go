// SPDX-License-Identifier: Apache-2.0

package actors

// ##rysh web lan and ##rysh web pair (design 119 S2, amendment r5: no
// Tailscale route). The lan door is the web UI over HTTPS on a LAN address
// with this session's own certificate, off unless the policy allows it
// (web/lan.go). A pairing link, made here on the host, carries a one-time
// code and the lan certificate's pin in its fragment, never a token: the new
// device still signs in with the password, and the code stands for the
// owner's approval. Pane output is streamed to every web device and kept in
// scrollback, so a pairing above view never prints its code (security-lead
// 15403): its link and QR go to owner-only files beside the login.

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
	"github.com/rysh-ai/rysh-cli-code/internal/web"
)

func (w *WorkspaceActor) handleWebLAN(out io.Writer, args []string) {
	sub := "status"
	if len(args) > 0 {
		sub = args[0]
	}
	running := w.webServer != nil && w.webServer.IsRunning()
	switch sub {
	case "status":
		if !running {
			fmt.Fprintf(out, "\n[rysh] web server is not running — no lan door\n")
			return
		}
		if _, port := w.webServer.LANAddr(); port == 0 {
			fmt.Fprintf(out, "\n[rysh] the lan door is closed\n")
			if !w.webServer.RemoteRules().LAN {
				fmt.Fprintf(out, "[rysh] the policy does not allow it: it needs remote.lan: true and lan in remote.routes (##policy)\n")
			}
			return
		}
		w.writeLANDoor(out)
	case "start":
		if !running {
			fmt.Fprintf(out, "\n[rysh] web server is not running — start it first: ##rysh web start\n")
			w.failRysh("web server is not running")
			return
		}
		host, port := web.DefaultLANHost(), web.DefaultLANPort
		for i := 1; i < len(args); i++ {
			switch a := args[i]; {
			case a == "--bind" && i+1 < len(args):
				i++
				host = args[i]
			case a == "--port" && i+1 < len(args):
				i++
				n, err := strconv.Atoi(args[i])
				if err != nil {
					ryshWriter(out).UsageLine("##rysh web lan start [--bind <ip>] [--port <n>]")
					w.failRyshUsage("--port needs a number, got %q", args[i])
					return
				}
				port = n
			default:
				ryshWriter(out).UsageLine("##rysh web lan start [--bind <ip>] [--port <n>]")
				w.failRyshUsage("unknown ##rysh web lan start argument %q", a)
				return
			}
		}
		if host == "" {
			fmt.Fprintf(out, "\n[rysh] no LAN address found on this machine — name one with --bind <ip>\n")
			w.failRysh("no LAN address found")
			return
		}
		if err := w.webServer.StartLAN(host, port); err != nil {
			fmt.Fprintf(out, "\n[rysh] the lan door did not open: %v\n", err)
			w.failRysh("lan door: %v", err)
			return
		}
		w.writeLANDoor(out)
		fmt.Fprintf(out, "[rysh] a device learns this pin only from ##rysh web pair (link or QR) or the relay route list, never on first use\n")
		fmt.Fprintf(out, "[rysh] ##rysh web lan stop closes it\n")
	case "stop":
		if !running {
			fmt.Fprintf(out, "\n[rysh] web server is not running — no lan door\n")
			return
		}
		if _, port := w.webServer.LANAddr(); port == 0 {
			fmt.Fprintf(out, "\n[rysh] the lan door is not open\n")
			return
		}
		if err := w.webServer.StopLAN(); err != nil {
			fmt.Fprintf(out, "\n[rysh] %v\n", err)
			w.failRysh("%v", err)
			return
		}
		fmt.Fprintf(out, "\n[rysh] the lan door is closed — the session and its other doors are untouched\n")
	default:
		ryshWriter(out).UsageLine("##rysh web lan [status|start [--bind <ip>] [--port <n>]|stop]")
		w.failRyshUsage("unknown ##rysh web lan subcommand")
	}
}

// writeLANDoor shows the open lan door's addresses and its pin.
func (w *WorkspaceActor) writeLANDoor(out io.Writer) {
	fmt.Fprintf(out, "\n[rysh] lan door open (HTTPS, this session's own certificate, sign-in required):\n")
	for _, r := range w.webServer.Routes() {
		if r.Kind == "lan" {
			fmt.Fprintf(out, "[rysh]   %s\n", r.URL)
		}
	}
	fmt.Fprintf(out, "[rysh] certificate SHA-256: %s\n", w.webServer.LANFingerprint())
}

// handleWebPair runs ##rysh web pair [--scope a,b]: a one-time pairing code,
// its link and a QR of it.
func (w *WorkspaceActor) handleWebPair(out io.Writer, args []string) {
	const usage = "##rysh web pair [--scope view,control,...]"
	var scopes []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--scope" || a == "--scopes" {
			if i+1 >= len(args) {
				ryshWriter(out).UsageLine(usage)
				w.failRyshUsage("--scope needs a list")
				return
			}
			i++
			a = args[i]
		}
		for _, s := range strings.Split(a, ",") {
			if s = strings.TrimSpace(s); s != "" {
				scopes = append(scopes, s)
			}
		}
	}
	if w.webServer == nil || !w.webServer.IsRunning() {
		fmt.Fprintf(out, "\n[rysh] web server is not running — start it first: ##rysh web start\n")
		w.failRysh("web server is not running")
		return
	}
	// No door, no link: say so before a code is made for nothing.
	probe, err := w.webServer.PairLink("")
	if err != nil {
		fmt.Fprintf(out, "\n[rysh] %v\n", err)
		w.failRysh("pair: %v", err)
		return
	}
	aboveView := false
	for _, s := range scopes {
		if s != "view" {
			aboveView = true
		}
	}
	var dir string
	if aboveView {
		// security-lead 15403 PR-2: a code that grants more than view does not
		// travel over plain HTTP.
		if !strings.HasPrefix(probe, "https://") {
			fmt.Fprintf(out, "\n[rysh] a pairing above view needs the lan door (HTTPS): ##rysh web lan start, then pair again\n")
			w.failRysh("pair: a pairing above view needs the lan door")
			return
		}
		if dir = w.webServer.PairDir(); dir == "" {
			fmt.Fprintf(out, "\n[rysh] a pairing above view needs a saved web login (its link is written beside it): ##rysh web auth username=<u> password=<p>\n")
			w.failRysh("pair: no saved web login")
			return
		}
	}
	p, code, err := w.webServer.DeviceAdmin().Pair(scopes)
	if err != nil {
		fmt.Fprintf(out, "\n[rysh] no pairing code: %v\n", err)
		w.failRysh("pair: %v", err)
		return
	}
	link, err := w.webServer.PairLink(code)
	if err != nil {
		fmt.Fprintf(out, "\n[rysh] %v\n", err)
		w.failRysh("pair: %v", err)
		return
	}
	if aboveView {
		if !strings.HasPrefix(link, "https://") { // the lan door closed meanwhile
			fmt.Fprintf(out, "\n[rysh] the lan door closed; pairing %s expires unused in 10 min: ##rysh web lan start, then pair again\n", p.ID)
			w.failRysh("pair: the lan door closed")
			return
		}
		// security-lead 15403 PR-1: never in the pane, its scrollback or history.
		txt, png, err := writePairFiles(dir, p.ID, link, time.Now())
		if err != nil {
			fmt.Fprintf(out, "\n[rysh] pairing %s was made but its link could not be written (%v); it expires unused in 10 min\n", p.ID, err)
			w.failRysh("pair: %v", err)
			return
		}
		fmt.Fprintf(out, "\n[rysh] pairing link %s (valid 10 min, single use; scopes %s) is not shown here: this pane is streamed to web devices and kept in scrollback\n", p.ID, strings.Join(p.Scopes, ","))
		fmt.Fprintf(out, "[rysh] open it on this machine outside rysh (Finder or Quick Look; never print it in a pane):\n  QR:   %s\n  link: %s\n", png, txt)
		fmt.Fprintf(out, "[rysh] the new device signs in with the web password and is approved at once; the link carries no token and no password\n")
		fmt.Fprintf(out, "[rysh] lan certificate SHA-256 (also in the link): %s\n", w.webServer.LANFingerprint())
		return
	}
	fmt.Fprintf(out, "\n[rysh] pairing link %s (valid 10 min, single use; scopes %s):\n", p.ID, strings.Join(p.Scopes, ","))
	fmt.Fprintf(out, "  %s\n", link)
	if qr, err := channels.QRHalfBlocks(link); err == nil {
		fmt.Fprintf(out, "%s", qr)
	}
	fmt.Fprintf(out, "[rysh] open it on the new device and sign in with the web password: it is approved at once (making the link here is your approval)\n")
	fmt.Fprintf(out, "[rysh] the link carries no token and no password; the code is in the part after #, which the browser never sends to a server\n")
	if fp := w.webServer.LANFingerprint(); fp != "" && strings.HasPrefix(link, "https://") {
		fmt.Fprintf(out, "[rysh] lan certificate SHA-256 (also in the link): %s\n", fp)
	} else if strings.HasPrefix(link, "http://") {
		// security-lead 15400 LOW-1: the shared door has no TLS.
		fmt.Fprintf(out, "[rysh] this link is plain HTTP (the shared door): anyone on the network path can read the code; for HTTPS open the lan door first (##rysh web lan start)\n")
	}
}

// pairFileKeep is how long a written pairing link is kept: its code is dead
// after 10 minutes, the files go at the next pair after this.
const pairFileKeep = 15 * time.Minute

// writePairFiles writes an above-view pairing's link (with a text QR) and a
// PNG QR, owner-only, into dir, and drops older ones. It returns both paths.
func writePairFiles(dir, id, link string, now time.Time) (string, string, error) {
	if err := privfile.MkdirAllOwnerOnly(dir); err != nil {
		return "", "", err
	}
	if old, err := os.ReadDir(dir); err == nil {
		for _, e := range old {
			if info, err := e.Info(); err == nil && info.Mode().IsRegular() && now.Sub(info.ModTime()) > pairFileKeep {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
	png, err := channels.QRPNG(link)
	if err != nil {
		return "", "", err
	}
	body := "rysh pairing link " + id + " (valid 10 min, single use; no token, no password). Open it on the new device:\n" + link + "\n"
	if qr, err := channels.QRHalfBlocks(link); err == nil {
		body += "\n" + qr
	}
	txtPath := filepath.Join(dir, id+".txt")
	pngPath := filepath.Join(dir, id+".png")
	if err := privfile.WriteFile(txtPath, []byte(body)); err != nil {
		return "", "", err
	}
	if err := privfile.WriteFile(pngPath, png); err != nil {
		_ = os.Remove(txtPath)
		return "", "", err
	}
	return txtPath, pngPath, nil
}
