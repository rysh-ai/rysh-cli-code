// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/boatmove"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
)

// ##boat move --fleet <tab> (FL-1, rr-order-211; design root
// out/fl-1-design.md, security-lead ledger 426): move every pane of a tab
// into ONE Boat sandbox. Without --yes it only shows what would leave the
// machine. A transcript goes only for a pane named in --with-transcript (or
// all); every other agent starts a new session there. --always-on (FL-2)
// asks the server to keep the sandbox up and restart its agents after a
// restart; the server refuses it past the account's cap. All or nothing: any
// failure deletes the sandbox, and no local pane is touched until every pane
// of the sandbox runs.

const boatFleetUsage = "##boat move --fleet <tab> [--with-transcript=<pane>,…|all] [--always-on] [--yes=<plan>]"

// boatFleetAPI is what a fleet move needs from the server client.
type boatFleetAPI interface {
	boatAPI
	SandboxStartFleet(ctx context.Context, id string, f hosted.FleetStart, idemPrefix string) (hosted.FleetStarted, error)
}

type boatFleetResult struct {
	Sandbox hosted.Sandbox
	// Panes maps each local pane key to its pane in the sandbox.
	Panes  map[string]string
	Seeded hosted.SeedResult
}

// boatFleetMove runs a fleet move. As boatMove, no model key leaves this
// machine (LK, ledger 394 b) and the sandbox has no ssh (NoSSH).
func boatFleetMove(ctx context.Context, api boatFleetAPI, f boatmove.Fleet, alwaysOn bool, pollEvery, timeout time.Duration) (res boatFleetResult, err error) {
	layout, err := f.Layout()
	if err != nil {
		return res, err
	}
	start := hosted.FleetStart{Layout: layout}
	for _, a := range f.Agents(boatSandboxCwd) {
		as := hosted.FleetAgentStart{Key: a.Key, Kind: a.Kind, Cwd: a.Cwd}
		if a.SessionID != "" {
			as.Resume = &hosted.AgentResume{SessionID: a.SessionID, Transcript: a.Transcript}
		}
		start.Agents = append(start.Agents, as)
	}
	// Refuse what the server would refuse before a sandbox exists.
	if err := start.Validate(); err != nil {
		return res, err
	}
	sb, err := api.SandboxCreate(ctx, hosted.SandboxCreateOptions{AlwaysOn: alwaysOn})
	if err != nil {
		return res, err
	}
	res.Sandbox = sb
	defer func() {
		if err != nil {
			// Nothing half-moved is left.
			_, _ = api.SandboxDelete(context.Background(), sb.ID)
		}
	}()
	idem := "move-" + sb.ID
	// boat-api (a): ONE seed for the whole fleet, each root in its own dir.
	err = f.WriteSeed(boatmove.MaxFile, func(part int, r io.Reader) error {
		got, err := api.SandboxSeed(ctx, sb.ID, part+1, idem, r)
		if err != nil {
			return fmt.Errorf("seed part %d: %w", part, err)
		}
		res.Seeded = got
		return nil
	})
	if err != nil {
		return res, err
	}
	started, err := api.SandboxStartFleet(ctx, sb.ID, start, idem)
	if err != nil {
		return res, fmt.Errorf("start the fleet: %w", err)
	}
	res.Panes = map[string]string{}
	for _, p := range started.Panes {
		res.Panes[p.Key] = p.Pane
	}
	for _, p := range f.Panes {
		if res.Panes[p.Key] == "" {
			return res, fmt.Errorf("the server made no pane for %s", p.Key)
		}
	}
	if err = boatWaitAllRunning(ctx, api, sb.ID, res.Panes, pollEvery, timeout); err != nil {
		return res, err
	}
	if f.Changed() {
		return res, errBoatMovedOn
	}
	return res, nil
}

// boatWaitAllRunning follows the sandbox's panes until every pane of the
// fleet runs; one that exits fails the move.
func boatWaitAllRunning(ctx context.Context, api boatAPI, id string, panes map[string]string, every, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if got, err := api.SandboxPanes(ctx, id); err == nil {
			status := map[string]string{}
			for _, p := range got {
				status[p.ID] = p.Status
			}
			up := 0
			for key, pane := range panes {
				switch status[pane] {
				case "running", "working", "idle", "needs_you", "needs-you":
					up++
				case "exited":
					return fmt.Errorf("pane %s exited in the sandbox before it was handed over", key)
				}
			}
			if up == len(panes) {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the fleet did not start in the sandbox within %s", timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(every):
		}
	}
}

// boatFleetInputs reads every pane of a tab for a fleet move.
func boatFleetInputs(tab *domain.TabSnapshot) ([]boatmove.FleetPaneIn, error) {
	if tab == nil || tab.Partial {
		return nil, errors.New("the tab's state could not be read; try again")
	}
	var in []boatmove.FleetPaneIn
	for _, lane := range tab.Lanes {
		laneName := lane.Name
		if laneName == "" {
			laneName = lane.ID
		}
		for _, g := range lane.PaneGroups {
			for i := range g.Panes {
				snap := &g.Panes[i]
				key := shortID(snap.ID)
				meta := snap.Meta
				if strings.TrimSpace(meta[boatMetaSandbox]) != "" {
					return nil, fmt.Errorf("pane %s is already in Boat (sandbox %s)", key, meta[boatMetaSandbox])
				}
				p := boatmove.FleetPaneIn{Key: key, Title: snap.Title, Lane: laneName, Fleet: map[string]string{}}
				for k, v := range meta {
					if strings.HasPrefix(k, "fleet.") {
						p.Fleet[k] = v
					}
				}
				kind, sid := strings.TrimSpace(meta[metaAgentKind]), strings.TrimSpace(meta[metaClaudeSessionID])
				if kind == "" && sid != "" {
					kind = "claude"
				}
				if kind == "" {
					p.Kind = "shell"
					p.Cwd = boatPaneCwd(snap)
				} else {
					p.Kind, p.SessionID = kind, sid
					if p.Cwd = strings.TrimSpace(meta[metaAgentCwd]); p.Cwd == "" {
						p.Cwd = boatPaneCwd(snap)
					}
				}
				in = append(in, p)
			}
		}
	}
	return in, nil
}

type boatFleetOpts struct {
	tab, yes string
	picks    []string
	alwaysOn bool
}

// parseBoatFleet reads ##boat move --fleet's arguments (after "move").
func parseBoatFleet(args []string) (o boatFleetOpts, err error) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() (string, error) {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return "", fmt.Errorf("%s needs a value", a)
			}
			i++
			return args[i], nil
		}
		switch {
		case strings.HasPrefix(a, "--fleet="):
			o.tab = strings.TrimPrefix(a, "--fleet=")
		case a == "--fleet":
			if o.tab, err = next(); err != nil {
				return o, err
			}
		case strings.HasPrefix(a, "--with-transcript="):
			for _, k := range strings.Split(strings.TrimPrefix(a, "--with-transcript="), ",") {
				if k = strings.TrimSpace(k); k != "" {
					o.picks = append(o.picks, k)
				}
			}
		case a == "--with-transcript":
			return o, errors.New("--with-transcript needs the panes whose transcript goes (--with-transcript=<pane>,… or all)")
		case a == "--always-on":
			o.alwaysOn = true
		case strings.HasPrefix(a, "--yes="):
			o.yes = strings.TrimPrefix(a, "--yes=")
		case a == "--yes" || a == "-y":
			if o.yes, err = next(); err != nil {
				return o, errors.New("--yes needs the plan shown by the preview (--yes=<plan>)")
			}
		default:
			return o, fmt.Errorf("unexpected %q", a)
		}
	}
	if strings.TrimSpace(o.tab) == "" {
		return o, errors.New("--fleet needs the tab to move")
	}
	return o, nil
}

type boatFleetMovedMsg struct {
	sourcePane string
	fleet      boatmove.Fleet
	local      map[string]string // pane key -> local pane id
	res        boatFleetResult
	err        error
}

func (w *WorkspaceActor) handleBoatFleet(out *strings.Builder, srcPane string, args []string) error {
	o := ryshWriter(out)
	opts, err := parseBoatFleet(args)
	if err != nil {
		o.Usage(boatFleetUsage)
		return err
	}
	tab := w.resolveTabArg(opts.tab)
	if tab == nil {
		return fmt.Errorf("no tab %q", opts.tab)
	}
	snap := w.queryTabSnapshot(tab.id)
	in, err := boatFleetInputs(snap)
	if err != nil {
		return err
	}
	local := map[string]string{}
	for _, l := range snap.Lanes {
		for _, g := range l.PaneGroups {
			for _, p := range g.Panes {
				local[shortID(p.ID)] = p.ID
			}
		}
	}
	f, err := boatmove.BuildFleet(tab.title, in, opts.picks, claudeProjectsDir())
	if err != nil {
		return err
	}
	o.Header(fmt.Sprintf("move tab %s (%d panes) to one Boat sandbox", tab.title, len(f.Panes)))
	for _, l := range f.Preview() {
		o.Row("%s", l)
	}
	o.Row("model   no model key leaves this machine (a Boat sandbox takes none): each agent signs in inside the sandbox")
	if opts.alwaysOn {
		o.Row("always on: the sandbox is not suspended when idle and its agents restart after a restart (refused past your account's cap)")
	}
	if opts.yes == "" {
		o.Row("nothing was sent; to move exactly this, repeat the command with --yes=%s", f.Digest())
		return nil
	}
	if opts.yes != f.Digest() {
		return fmt.Errorf("the fleet changed since the preview (plan %s, now %s); nothing was sent: review it again", opts.yes, f.Digest())
	}
	api, _, err := w.hostedTools()
	if err != nil {
		return err
	}
	bapi, ok := boatMoveClient(api).(boatFleetAPI)
	if !ok {
		return errors.New("this build's server client has no fleet moves")
	}
	o.Row("moving… every local agent keeps running until every pane of the sandbox is up (a new sandbox installs claude first: this can take several minutes)")
	system, self := w.actorSystem, w.selfPID
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), boatMoveTimeout)
		defer cancel()
		res, err := boatFleetMove(ctx, bapi, f, opts.alwaysOn, 2*time.Second, 5*time.Minute)
		if system != nil && self != nil {
			system.Root.Send(self, &boatFleetMovedMsg{sourcePane: srcPane, fleet: f, local: local, res: res, err: err})
		}
	}()
	return nil
}

// onBoatFleetMoved finishes a fleet move on the mailbox: the hand-over.
func (w *WorkspaceActor) onBoatFleetMoved(m *boatFleetMovedMsg) {
	var out strings.Builder
	o := ryshWriter(&out)
	if m.err != nil {
		o.Header("fleet move failed: nothing changed here")
		o.Row("%v", m.err)
		o.Row("no local pane was touched; the sandbox, if one was made, was deleted")
		_ = w.pub.SendPaneRyshOutput(m.sourcePane, out.String())
		return
	}
	for _, p := range m.fleet.Panes {
		pane := m.local[p.Key]
		if pane == "" {
			continue
		}
		if p.Kind != "shell" {
			// The sandbox runs this agent now: stop the local one.
			_ = ansaSendKeys(w.pub, pane, [][]byte{{0x1b}})
			_ = ansaTypeIntoPane(w.pub, pane, "/exit")
		}
		w.stampBoatLink(pane, m.res.Sandbox.ID, m.res.Panes[p.Key])
	}
	o.Header("fleet moved to Boat")
	o.Row("sandbox %s, %d panes", m.res.Sandbox.ID, len(m.res.Panes))
	o.Row("sent    %d files, %s", m.res.Seeded.Files, boatSize(m.res.Seeded.Bytes))
	o.Row("%s", boatRateLine(m.res.Sandbox.Units, m.res.Sandbox.PricePerHour))
	var agents []string
	for _, p := range m.fleet.Panes {
		if p.Kind != "shell" {
			agents = append(agents, m.res.Panes[p.Key])
		}
	}
	for _, r := range boatReachRows(m.res.Sandbox.ID, agents...) {
		o.Row("%s", r)
	}
	_ = w.pub.SendPaneRyshOutput(m.sourcePane, out.String())
}
