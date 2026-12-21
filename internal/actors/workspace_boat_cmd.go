// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/boatmove"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
)

// ##boat move (BP "Run this pane in Boat"): move an agent pane's repository
// and session into a new Boat sandbox. Without --yes it only shows what would
// leave the machine. With --yes the move runs off the mailbox; when the
// sandbox's agent is running, the local agent is stopped (ESC, then /exit)
// and the hand-over says how to reach it through the API (NoSSH: no remote
// tab). Until then the local agent is never touched, and a failed move
// deletes its sandbox.

// boatUsage leaves out ##boat back while it is off (boatBackOff; 5c3a1839 row
// 2175 PO-1). With the boatmove fix it comes back as
// "| ##boat back [<pane>] | ##boat back <sandbox> --into <dir>".
const boatUsage = "##boat move [<pane>] [--with-transcript --yes=<plan>] | " + boatFleetUsage + " | ##boat attach <sandbox>"

// boatMoveTimeout bounds a whole move (upload + agent start).
const boatMoveTimeout = 30 * time.Minute

type boatMovedMsg struct {
	sourcePane, pane string
	res              boatMoveResult
	// manifest is what the move sent, kept for the way back (##boat back).
	manifest boatmove.Manifest
	err      error
}

// parseBoatMove reads the pane, the consent (--yes=<plan digest> or --yes
// <digest>: the digest the preview showed, so consent is for exactly that
// plan) and --with-transcript (the separate consent to send the whole
// session transcript).
func parseBoatMove(args []string) (pane, yes string, transcript bool, err error) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case strings.HasPrefix(a, "--yes="):
			yes = strings.TrimPrefix(a, "--yes=")
		case a == "--yes" || a == "-y":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return "", "", false, errors.New("--yes needs the plan shown by the preview (--yes=<plan>)")
			}
			i++
			yes = args[i]
		case a == "--with-transcript":
			transcript = true
		case strings.HasPrefix(a, "-"):
			return "", "", false, fmt.Errorf("unknown flag %q", a)
		case pane == "":
			pane = a
		default:
			return "", "", false, fmt.Errorf("one pane at a time")
		}
	}
	return pane, yes, transcript, nil
}

// boatMoveInputs reads what a move needs from the pane's meta.
func boatMoveInputs(snap *domain.PaneSnapshot) (kind, sessionID, cwd string, err error) {
	if snap == nil {
		return "", "", "", errors.New("no such pane")
	}
	meta := snap.Meta
	kind = strings.TrimSpace(meta[metaAgentKind])
	sessionID = strings.TrimSpace(meta[metaClaudeSessionID])
	if kind == "" && sessionID != "" {
		kind = "claude"
	}
	if kind == "" {
		return "", "", "", errors.New("this pane runs no agent rysh knows (start one with ##claude)")
	}
	if sessionID == "" {
		return "", "", "", errors.New("this pane has no claude.session_id, so its session cannot move")
	}
	cwd = strings.TrimSpace(meta[metaAgentCwd])
	if cwd == "" {
		cwd = boatPaneCwd(snap)
	}
	if cwd == "" {
		return "", "", "", errors.New("this pane's directory cannot be read, so it cannot move (cd into the repository and re-run)")
	}
	return kind, sessionID, cwd, nil
}

// boatPaneCwd is the directory a move sends from when the pane carries no
// agent.cwd: the foreground program's own directory first (claude files its
// session under it, and a `cd dir && claude` line never reaches a new prompt,
// so the OSC 7 report can be stale), then the shell's live directory, OSC 7
// and the startup directory. Never the daemon's own directory: "" refuses the
// move (FL1-5).
func boatPaneCwd(snap *domain.PaneSnapshot) string {
	if snap == nil {
		return ""
	}
	if d := procCwd(snap.ProgramPGID); d != "" {
		return d
	}
	if d := procCwd(foregroundProcForPID(snap.ShellPID)); d != "" {
		return d
	}
	if d := procCwd(snap.ShellPID); d != "" {
		return d
	}
	if d := strings.TrimSpace(snap.ShellCwd); d != "" {
		return d
	}
	if d := strings.TrimSpace(snap.StartupDir); d != "" {
		if info, err := os.Stat(d); err == nil && info.IsDir() {
			return d
		}
	}
	return ""
}

func (w *WorkspaceActor) handleBoatCommand(out *strings.Builder, srcPane string, args []string) error {
	o := ryshWriter(out)
	if len(args) == 2 && args[0] == "attach" {
		return w.boatAttach(out, args[1])
	}
	if len(args) > 0 && args[0] == "back" {
		return w.handleBoatBack(out, srcPane, args[1:])
	}
	if len(args) == 0 || args[0] != "move" {
		o.Usage(boatUsage)
		return errors.New("usage: " + boatUsage)
	}
	for _, a := range args[1:] {
		if a == "--fleet" || strings.HasPrefix(a, "--fleet=") {
			return w.handleBoatFleet(out, srcPane, args[1:])
		}
	}
	ref, yes, withTranscript, err := parseBoatMove(args[1:])
	if err != nil {
		o.Usage(boatUsage)
		return err
	}
	pane := srcPane
	if ref != "" {
		if pane = w.resolvePaneID(ref); pane == "" {
			return fmt.Errorf("no pane %q", ref)
		}
	}
	kind, sid, cwd, err := boatMoveInputs(w.paneSnapshotByID(pane))
	if err != nil {
		return err
	}
	plan, err := boatmove.Build(cwd, kind, sid, claudeProjectsDir())
	if err != nil {
		return err
	}
	o.Header("move pane " + shortID(pane) + " to a Boat sandbox")
	for _, l := range plan.Preview() {
		o.Row("%s", l)
	}
	o.Row("model   no model key leaves this machine (a Boat sandbox takes none): the agent signs in inside the sandbox")
	if yes == "" {
		o.Row("nothing was sent; to move exactly this: ##boat move %s --with-transcript --yes=%s", shortID(pane), plan.Digest())
		return nil
	}
	if yes != plan.Digest() {
		return fmt.Errorf("the files changed since the preview (plan %s, now %s); nothing was sent: review it again with ##boat move %s", yes, plan.Digest(), shortID(pane))
	}
	if !withTranscript {
		return errors.New("the move sends the whole session transcript: add --with-transcript to agree (nothing was sent)")
	}
	api, _, err := w.hostedTools()
	if err != nil {
		return err
	}
	bapi, ok := boatMoveClient(api).(boatAPI)
	if !ok {
		return errors.New("this build's server client has no sandbox moves")
	}
	o.Row("moving… the local agent keeps running until the sandbox's agent is up (a new sandbox installs claude first: this can take several minutes)")
	system, self := w.actorSystem, w.selfPID
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), boatMoveTimeout)
		defer cancel()
		// The way back's record: what is sent, as hashes. Without it no move.
		m, err := plan.Manifest()
		var res boatMoveResult
		if err == nil {
			res, err = boatMove(ctx, bapi, plan, 2*time.Second, 5*time.Minute)
		}
		if system != nil && self != nil {
			system.Root.Send(self, &boatMovedMsg{sourcePane: srcPane, pane: pane, res: res, manifest: m, err: err})
		}
	}()
	return nil
}

// onBoatMoved finishes a move on the mailbox: the hand-over.
func (w *WorkspaceActor) onBoatMoved(m *boatMovedMsg) {
	var out strings.Builder
	o := ryshWriter(&out)
	if m.err != nil {
		o.Header("move failed: nothing changed here")
		o.Row("%v", m.err)
		o.Row("the local agent was not touched; the sandbox, if one was made, was deleted")
		_ = w.pub.SendPaneRyshOutput(m.sourcePane, out.String())
		return
	}
	// The sandbox's agent runs on the same session: stop the local one.
	_ = ansaSendKeys(w.pub, m.pane, [][]byte{{0x1b}})
	_ = ansaTypeIntoPane(w.pub, m.pane, "/exit")
	w.stampBoatLink(m.pane, m.res.Sandbox.ID, m.res.RemotePane)
	keepErr := keepBoatManifest(m.manifest, m.res)
	o.Header("moved to Boat")
	o.Row("sandbox %s, agent pane %s", m.res.Sandbox.ID, shortID(m.res.RemotePane))
	o.Row("sent    %d files, %s", m.res.Seeded.Files, boatSize(m.res.Seeded.Bytes))
	o.Row("%s", boatRateLine(m.res.Sandbox.Units, m.res.Sandbox.PricePerHour))
	for _, r := range boatReachRows(m.res.Sandbox.ID, m.res.RemotePane) {
		o.Row("%s", r)
	}
	switch {
	case boatBackOff:
		// Nothing offers the way back while it is off (PO-1).
		o.Row("back    not in this release: the work and the session stay in the sandbox")
	case keepErr != nil:
		o.Row("back    the move's record was not kept (%v): bring it into a new directory with ##boat back %s --into <dir>", keepErr, m.res.Sandbox.ID)
	default:
		o.Row("back    ##boat back %s brings the work and the session back here", shortID(m.pane))
	}
	_ = w.pub.SendPaneRyshOutput(m.sourcePane, out.String())
}

func boatSize(n int64) string {
	if n >= 1<<20 {
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d bytes", n)
}

// boatRateLine is the billing line (contract D): units always, the price per
// unit-hour only while billing is on.
func boatRateLine(units int, p *hosted.Price) string {
	if units < 1 {
		units = 1
	}
	if p == nil {
		return fmt.Sprintf("size    %d unit(s); no price shown (billing is off)", units)
	}
	cur := strings.ToUpper(p.Currency)
	return fmt.Sprintf("size    %d unit(s) at %d.%02d %s per unit-hour (%d.%02d %s an hour)", units,
		p.AmountMinor/100, p.AmountMinor%100, cur, p.AmountMinor*int64(units)/100, p.AmountMinor*int64(units)%100, cur)
}

// boatAttach is ##boat attach <sandbox>: how to reach a Boat run (a run
// moved earlier). Boat runs have no ssh (NoSSH), so there is no remote tab:
// the run is checked on the sandboxes API and reached through it.
func (w *WorkspaceActor) boatAttach(out *strings.Builder, id string) error {
	conn, err := hostedConn(w.cfg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), boatAttachTimeout)
	defer cancel()
	if err := boatRunCheck(ctx, &hosted.Client{Conn: conn}, id); err != nil {
		return err
	}
	o := ryshWriter(out)
	o.Header("Boat run " + id)
	for _, r := range boatReachRows(id) {
		o.Row("%s", r)
	}
	return nil
}
