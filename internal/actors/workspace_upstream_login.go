// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/upstream"
)

// upstreamLoginDefaultServer is the server `##upstream login` signs in to
// when none is named.
const upstreamLoginDefaultServer = "https://api.rysh.ai"

// upstreamLoginNotice prints async login text in the pane that asked. A test
// replaces it.
var upstreamLoginNotice = func(w *WorkspaceActor, paneID, text string) { meetingNotice(w.pub, paneID, text) }

// msgUpstreamLoginDone carries the device flow's end back to the mailbox. The
// key lives only in memory; nothing logs this message.
type msgUpstreamLoginDone struct {
	paneID string
	base   string
	apiKey string
	err    error
}

// handleUpstreamLogin runs `##upstream login [server]` and `##upstream login
// cancel` (PHONE-SIGNIN, E-142): the computer shows a code and a QR, a
// signed-in phone (or the rysh.ai web) approves it, and the minted key is
// applied like ##upstream connect. The poll runs off the mailbox; its end is
// applied on it.
func (w *WorkspaceActor) handleUpstreamLogin(out io.Writer, paneID string, args []string) {
	o := ryshWriter(out)
	server := upstreamLoginDefaultServer
	if len(args) > 0 && strings.TrimSpace(args[0]) != "" {
		server = strings.TrimSpace(args[0])
	}
	if server == "cancel" {
		if w.upstreamLoginCancel == nil {
			o.Row("[rysh] no sign-in is waiting")
			return
		}
		w.upstreamLoginCancel()
		o.Row("[rysh] sign-in cancelled")
		return
	}
	base, err := upstream.CheckKeyBase(server)
	if err != nil {
		o.Header("upstream login failed")
		o.Row("  %v", err)
		w.failRysh("upstream login: %v", err)
		return
	}
	if w.upstreamLoginCancel != nil {
		o.Row("[rysh] a sign-in is already waiting — ##upstream login cancel stops it")
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	w.upstreamLoginCancel = cancel
	w.upstreamLoginPane = paneID
	label, _ := os.Hostname()
	go func() {
		key, err := upstream.DeviceLogin(ctx, upstream.DeviceLoginOpts{
			Base: base, Label: label,
			Show: func(c upstream.DeviceCode) { upstreamLoginNotice(w, paneID, renderDeviceCode(c)) },
		})
		w.meetingSelf(&msgUpstreamLoginDone{paneID: paneID, base: base, apiKey: key, err: err})
	}()
	o.Header("upstream login")
	o.Row("  asking %s for a sign-in code ...", base)
	o.Row("  ##upstream login cancel stops waiting")
}

// renderDeviceCode is what the pane shows while the phone approves.
func renderDeviceCode(c upstream.DeviceCode) string {
	var b strings.Builder
	b.WriteString("\n[rysh] sign in this computer from your phone\n")
	link := c.VerificationURIComplete
	if link == "" {
		link = c.VerificationURI
	}
	if q, err := channels.QRHalfBlocks(link); err == nil && link != "" {
		b.WriteString(q)
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "  scan the code, or open %s and enter %s\n", c.VerificationURI, c.UserCode)
	fmt.Fprintf(&b, "  check the code on the phone matches before you approve\n")
	fmt.Fprintf(&b, "  the code expires in %d min\n", (c.ExpiresIn+59)/60)
	return b.String()
}

// handleUpstreamLoginDone applies the end of a device login on the mailbox.
func (w *WorkspaceActor) handleUpstreamLoginDone(m *msgUpstreamLoginDone) {
	w.upstreamLoginCancel = nil
	w.upstreamLoginPane = ""
	if m.err != nil {
		if !errors.Is(m.err, context.Canceled) {
			upstreamLoginNotice(w, m.paneID, fmt.Sprintf("\n[rysh] upstream login failed: %v\n  nothing was written to rysh.config.yaml\n", m.err))
		}
		return
	}
	var b strings.Builder
	w.finishUpstreamLogin(&b, m.base, m.apiKey)
	upstreamLoginNotice(w, m.paneID, b.String())
}

// stopUpstreamLoginIfPaneClosed cancels the waiting sign-in when its pane goes.
func (w *WorkspaceActor) stopUpstreamLoginIfPaneClosed(paneID string) {
	if w.upstreamLoginCancel != nil && paneID == w.upstreamLoginPane {
		w.upstreamLoginCancel()
	}
}

// finishUpstreamLogin applies the key a device login minted, against the base
// that was polled and nothing else (DV-4).
func (w *WorkspaceActor) finishUpstreamLogin(out io.Writer, base, apiKey string) {
	w.applyUpstreamKey(ryshWriter(out), "login", base, apiKey)
}
