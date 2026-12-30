// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/board"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/fleet"
	"github.com/rysh-ai/rysh-cli-code/internal/fleetboard"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/session"
)

// defaultTimeout bounds a CLI request/reply against the daemon.
//
// 5s was too tight for scripted use. A structural command does real work
// before it can answer — `##new grid 2x2` spawns four PTYs, `##forge add`
// ingests a spec and generates artifacts — and on a loaded machine those
// exceed 5s and come back as "timeout waiting for reply", which reads like the
// daemon is broken rather than busy. A human typing into a pane never saw this
// because the TUI does not use this path.
//
// 30s is chosen to cover the slowest structural command comfortably while
// still failing fast enough that a genuinely wedged daemon does not hang a
// script for minutes. `rysh prompt` and `rysh run`, which wait for an agentic
// turn, have their own much longer budgets and do not use this.
const defaultTimeout = 30 * time.Second

// SessionNotFoundError is a session name with no record. Its text is fixed:
// rysh-server matches it (C6c), and rysh exec --json names it by code too.
type SessionNotFoundError struct{ Name string }

func (e *SessionNotFoundError) Error() string { return fmt.Sprintf("session %q not found", e.Name) }

// resolveSession finds a running or detached session by name (or default) and
// returns its record. The session's NATS server must be reachable.
func resolveSession(store *session.Store, name string) (session.Record, error) {
	if name == "" {
		name = "default"
	}
	rec, err := store.Get(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return session.Record{}, &SessionNotFoundError{Name: name}
		}
		return session.Record{}, err
	}
	if rec.NATSPort <= 0 {
		return session.Record{}, fmt.Errorf("session %q has no NATS port recorded", name)
	}
	if rec.PID > 0 && !session.ProcessAlive(rec.PID) {
		return session.Record{}, fmt.Errorf("session %q process (PID %d) is not alive", name, rec.PID)
	}
	if rec.State != "running" && rec.State != "detached" {
		return session.Record{}, fmt.Errorf("session %q is not running (state: %s)", name, rec.State)
	}
	return rec, nil
}

// connect creates a Client to a running session.
func connect(store *session.Store, sessionName string) (*Client, error) {
	rec, err := resolveSession(store, sessionName)
	if err != nil {
		return nil, err
	}
	// Set the NATS topic prefix to match the running session.
	msg.SetSessionPrefix(rec.Name)
	return NewClient(rec.NATSPort, rec.Name)
}

// Connect opens a client against a running (or detached) session by name,
// setting the NATS subject prefix to match it.
//
// Exported for `rysh prompt`, which needs a long-lived connection it can
// subscribe on rather than the single request/reply the helpers here wrap.
func Connect(store *session.Store, sessionName string) (*Client, error) {
	return connect(store, sessionName)
}

// ConnectPersistent is Connect with a connection that reconnects forever, for
// `rysh board listen`. See NewPersistentClient.
func ConnectPersistent(store *session.Store, sessionName string) (*Client, error) {
	rec, err := resolveSession(store, sessionName)
	if err != nil {
		return nil, err
	}
	msg.SetSessionPrefix(rec.Name)
	return NewPersistentClient(rec.NATSPort, rec.Name)
}

// getSnapshot fetches the workspace snapshot from a running session.
func getSnapshot(c *Client) (*domain.WorkspaceSnapshot, error) {
	reply, err := c.RequestSnapshot(defaultTimeout)
	if err != nil {
		return nil, fmt.Errorf("fetch snapshot: %w", err)
	}
	sr, ok := reply.(*msg.MsgWorkspaceSnapshotReply)
	if !ok {
		return nil, fmt.Errorf("unexpected snapshot reply type: %T", reply)
	}
	return &sr.Snapshot, nil
}

// cliRequest sends a CLI request to workspace and parses the CLIResponse.
func cliRequest(c *Client, message interface{}) (*msg.MsgCLIResponse, error) {
	reply, err := c.Request(message, defaultTimeout)
	if err != nil {
		return nil, err
	}
	resp, ok := reply.(*msg.MsgCLIResponse)
	if !ok {
		return nil, fmt.Errorf("unexpected response type: %T", reply)
	}
	return resp, nil
}

// ---------------------------------------------------------------------------
// Tab commands
// ---------------------------------------------------------------------------

// TabList lists all tabs in the running session.
func TabList(store *session.Store, sessionName string) error {
	c, err := connect(store, sessionName)
	if err != nil {
		return err
	}
	defer c.Close()

	snap, err := getSnapshot(c)
	if err != nil {
		return err
	}

	fmt.Printf("TABS (%d total)\n", len(snap.Tabs))
	fmt.Println(strings.Repeat("-", 80))
	for i, tab := range snap.Tabs {
		marker := "  "
		if tab.ID == snap.ActiveTabID {
			marker = "> "
		}
		totalPanes := domain.CountPanesInTab(&tab)
		pipeLabel := ""
		if tab.PipelineEnabled {
			pipeLabel = "  [pipeline]"
		}
		fmt.Printf("%s[%d] %-20s  id=%s  lanes=%d  panes=%d%s\n",
			marker, i+1, tab.Title, tab.ID, len(tab.Lanes), totalPanes, pipeLabel)
	}
	return nil
}

// TabCreate creates a new tab.
func TabCreate(store *session.Store, sessionName string) error {
	c, err := connect(store, sessionName)
	if err != nil {
		return err
	}
	defer c.Close()

	resp, err := cliRequest(c, &msg.MsgCLICreateTab{})
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("create tab: %s", resp.Error)
	}
	fmt.Printf("created tab %s\n", resp.ID)
	return nil
}

// TabDelete deletes a tab by ID.
func TabDelete(store *session.Store, sessionName, tabID string) error {
	c, err := connect(store, sessionName)
	if err != nil {
		return err
	}
	defer c.Close()

	resp, err := cliRequest(c, &msg.MsgCLIDeleteTab{TabID: tabID})
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("delete tab: %s", resp.Error)
	}
	fmt.Printf("deleted tab %s\n", tabID)
	return nil
}

// ---------------------------------------------------------------------------
// Lane commands
// ---------------------------------------------------------------------------

// LaneList lists all lanes in a tab.
func LaneList(store *session.Store, sessionName, tabID string) error {
	c, err := connect(store, sessionName)
	if err != nil {
		return err
	}
	defer c.Close()

	snap, err := getSnapshot(c)
	if err != nil {
		return err
	}

	// Find the target tab.
	var tab *domain.TabSnapshot
	for i := range snap.Tabs {
		if tabID == "" {
			if snap.Tabs[i].ID == snap.ActiveTabID {
				tab = &snap.Tabs[i]
				break
			}
		} else if snap.Tabs[i].ID == tabID {
			tab = &snap.Tabs[i]
			break
		}
	}
	if tab == nil {
		if tabID == "" {
			return fmt.Errorf("no active tab found")
		}
		return fmt.Errorf("tab %q not found", tabID)
	}

	fmt.Printf("LANES in tab %q (%d lanes)\n", tab.Title, len(tab.Lanes))
	fmt.Println(strings.Repeat("-", 80))
	for i, lane := range tab.Lanes {
		totalPanes := domain.CountPanesInLane(&lane)
		marker := "  "
		if lane.ActivePaneID == tab.ActivePaneID {
			marker = "> "
		}
		fmt.Printf("%s[%d] id=%s  flex=%d  groups=%d  panes=%d\n",
			marker, i+1, lane.ID, lane.Flex, len(lane.PaneGroups), totalPanes)
	}
	return nil
}

// LaneCreate creates a new lane in the specified tab.
func LaneCreate(store *session.Store, sessionName, tabID string) error {
	c, err := connect(store, sessionName)
	if err != nil {
		return err
	}
	defer c.Close()

	resp, err := cliRequest(c, &msg.MsgCLICreateLane{TabID: tabID})
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("create lane: %s", resp.Error)
	}
	fmt.Printf("created lane in tab %s\n", tabID)
	return nil
}

// LaneDelete deletes a lane by ID.
func LaneDelete(store *session.Store, sessionName, tabID, laneID string) error {
	c, err := connect(store, sessionName)
	if err != nil {
		return err
	}
	defer c.Close()

	resp, err := cliRequest(c, &msg.MsgCLIDeleteLane{TabID: tabID, LaneID: laneID})
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("delete lane: %s", resp.Error)
	}
	fmt.Printf("deleted lane %s\n", laneID)
	return nil
}

// ---------------------------------------------------------------------------
// PaneGroup commands
// ---------------------------------------------------------------------------

// PaneGroupList lists all pane groups.
func PaneGroupList(store *session.Store, sessionName, tabID, laneID string) error {
	c, err := connect(store, sessionName)
	if err != nil {
		return err
	}
	defer c.Close()

	snap, err := getSnapshot(c)
	if err != nil {
		return err
	}

	// Find the target tab.
	var tab *domain.TabSnapshot
	for i := range snap.Tabs {
		if tabID == "" {
			if snap.Tabs[i].ID == snap.ActiveTabID {
				tab = &snap.Tabs[i]
				break
			}
		} else if snap.Tabs[i].ID == tabID {
			tab = &snap.Tabs[i]
			break
		}
	}
	if tab == nil {
		return fmt.Errorf("tab not found")
	}

	fmt.Printf("PANE GROUPS in tab %q\n", tab.Title)
	fmt.Println(strings.Repeat("-", 80))
	for li, lane := range tab.Lanes {
		if laneID != "" && lane.ID != laneID {
			continue
		}
		fmt.Printf("  lane %d (id=%s  flex=%d)\n", li+1, lane.ID, lane.Flex)
		for gi, g := range lane.PaneGroups {
			fmt.Printf("    [group %d] id=%s  panes=%d\n", gi+1, g.ID, len(g.Panes))
			for pi, p := range g.Panes {
				marker := "        "
				if p.ID == tab.ActivePaneID {
					marker = "      > "
				}
				fmt.Printf("%s[%d] %-16s  id=%s\n", marker, pi+1, p.Title, p.ID)
			}
		}
	}
	return nil
}

// PaneGroupCreate creates a new pane group (split down) in the specified lane.
func PaneGroupCreate(store *session.Store, sessionName, tabID, laneID string) error {
	c, err := connect(store, sessionName)
	if err != nil {
		return err
	}
	defer c.Close()

	resp, err := cliRequest(c, &msg.MsgCLICreatePaneGroup{TabID: tabID, LaneID: laneID})
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("create pane-group: %s", resp.Error)
	}
	fmt.Printf("created pane group\n")
	return nil
}

// PaneGroupDelete deletes a pane group by ID.
func PaneGroupDelete(store *session.Store, sessionName, tabID, laneID, paneGroupID string) error {
	c, err := connect(store, sessionName)
	if err != nil {
		return err
	}
	defer c.Close()

	resp, err := cliRequest(c, &msg.MsgCLIDeletePaneGroup{TabID: tabID, LaneID: laneID, PaneGroupID: paneGroupID})
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("delete pane-group: %s", resp.Error)
	}
	fmt.Printf("deleted pane group %s\n", paneGroupID)
	return nil
}

// ---------------------------------------------------------------------------
// Pane commands
// ---------------------------------------------------------------------------

// PaneList lists panes in the specified tab and lane.
func PaneList(store *session.Store, sessionName, tabID, laneID string) error {
	c, err := connect(store, sessionName)
	if err != nil {
		return err
	}
	defer c.Close()

	snap, err := getSnapshot(c)
	if err != nil {
		return err
	}

	// Find the target tab.
	var tab *domain.TabSnapshot
	for i := range snap.Tabs {
		if snap.Tabs[i].ID == tabID {
			tab = &snap.Tabs[i]
			break
		}
	}
	if tab == nil {
		return fmt.Errorf("tab %q not found", tabID)
	}

	// Find the target lane.
	var lane *domain.LaneSnapshot
	for i := range tab.Lanes {
		if tab.Lanes[i].ID == laneID {
			lane = &tab.Lanes[i]
			break
		}
	}
	if lane == nil {
		return fmt.Errorf("lane %q not found in tab %q", laneID, tabID)
	}

	totalPanes := domain.CountPanesInLane(lane)

	fmt.Printf("PANES in lane %s, tab %s (%d total)\n", laneID, tab.Title, totalPanes)
	fmt.Println(strings.Repeat("-", 80))
	for _, g := range lane.PaneGroups {
		for pi, p := range g.Panes {
			marker := "  "
			if p.ID == snap.ActivePaneID {
				marker = "> "
			}
			groupLabel := ""
			if len(g.Panes) > 1 {
				groupLabel = fmt.Sprintf("  [stack %d/%d]", pi+1, len(g.Panes))
			}
			fmt.Printf("%s%-16s  mode=%-6s  status=%-10s  id=%s  group=%s%s\n",
				marker, p.Title, p.Mode, p.Status, p.ID, g.ID, groupLabel)
		}
	}
	return nil
}

// PaneCreate creates a new pane in the specified tab and lane.
// If paneGroupID is empty, a new pane-group is auto-created first.
// If paneGroupID is provided, a stacked pane is added to the existing group.
func PaneCreate(store *session.Store, sessionName, tabID, laneID, paneGroupID string) error {
	c, err := connect(store, sessionName)
	if err != nil {
		return err
	}
	defer c.Close()

	if paneGroupID != "" {
		// Create a stacked pane inside an existing pane-group.
		resp, err := cliRequest(c, &msg.MsgCLICreateStackedPane{
			TabID:       tabID,
			LaneID:      laneID,
			PaneGroupID: paneGroupID,
		})
		if err != nil {
			return err
		}
		if !resp.OK {
			return fmt.Errorf("create pane in group %s: %s", paneGroupID, resp.Error)
		}
		fmt.Printf("created pane in pane-group %s\n", paneGroupID)
	} else {
		// No pane-group specified: auto-create a new pane-group (with its
		// initial pane) in the specified lane.
		resp, err := cliRequest(c, &msg.MsgCLICreatePaneGroup{TabID: tabID, LaneID: laneID})
		if err != nil {
			return err
		}
		if !resp.OK {
			return fmt.Errorf("create pane: %s", resp.Error)
		}
		fmt.Printf("created pane (new pane-group in lane %s)\n", laneID)
	}
	return nil
}

// PaneDelete deletes a pane by ID.
func PaneDelete(store *session.Store, sessionName, paneID string) error {
	c, err := connect(store, sessionName)
	if err != nil {
		return err
	}
	defer c.Close()

	resp, err := cliRequest(c, &msg.MsgCLIDeletePane{PaneID: paneID})
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("delete pane: %s", resp.Error)
	}
	fmt.Printf("deleted pane %s\n", paneID)
	return nil
}

// ---------------------------------------------------------------------------
// Stacked pane commands
// ---------------------------------------------------------------------------

// StackedPaneList lists stacked panes in a pane group.
func StackedPaneList(store *session.Store, sessionName, paneGroupID string) error {
	c, err := connect(store, sessionName)
	if err != nil {
		return err
	}
	defer c.Close()

	snap, err := getSnapshot(c)
	if err != nil {
		return err
	}

	found := false
	for _, tab := range snap.Tabs {
		for _, lane := range tab.Lanes {
			for _, g := range lane.PaneGroups {
				if paneGroupID != "" && g.ID != paneGroupID {
					continue
				}
				if len(g.Panes) <= 1 && paneGroupID == "" {
					continue
				}
				found = true
				fmt.Printf("STACKED PANES in group %s (%d panes)\n", g.ID, len(g.Panes))
				fmt.Println(strings.Repeat("-", 80))
				for pi, p := range g.Panes {
					marker := "  "
					if pi == 0 {
						marker = "> "
					}
					fmt.Printf("%s[%d] %-16s  mode=%-6s  status=%-10s  id=%s\n",
						marker, pi+1, p.Title, p.Mode, p.Status, p.ID)
				}
			}
		}
	}
	if !found {
		if paneGroupID != "" {
			return fmt.Errorf("pane group %q not found or has no stacked panes", paneGroupID)
		}
		fmt.Println("no stacked pane groups found")
	}
	return nil
}

// StackedPaneCreate creates a new stacked pane in the specified pane group.
func StackedPaneCreate(store *session.Store, sessionName, tabID, laneID, paneGroupID string) error {
	c, err := connect(store, sessionName)
	if err != nil {
		return err
	}
	defer c.Close()

	resp, err := cliRequest(c, &msg.MsgCLICreateStackedPane{
		TabID:       tabID,
		LaneID:      laneID,
		PaneGroupID: paneGroupID,
	})
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("create stacked pane: %s", resp.Error)
	}
	fmt.Printf("created stacked pane\n")
	return nil
}

// ---------------------------------------------------------------------------
// Rysh ## system command
// ---------------------------------------------------------------------------

// RyshCommand runs a "##" system command on a running/detached session and
// prints its output. It is the command-line equivalent of typing a "##" command
// in a pane. command is the rysh command body WITHOUT the leading "##" (e.g.
// "cmd echo hailo", "pane info", "tab list"). tabID/paneID select the target
// pane; empty values fall back to the tab's / workspace's active pane.
func RyshCommand(store *session.Store, sessionName, tabID, paneID, command string) error {
	resp, err := RyshCommandResult(store, sessionName, tabID, paneID, command)
	if err != nil {
		return err
	}
	if resp.Output != "" {
		out := strings.TrimRight(resp.Output, "\n")
		if out != "" {
			fmt.Println(out)
		}
	}
	if !resp.OK {
		if resp.Error != "" {
			return fmt.Errorf("%s", resp.Error)
		}
		return fmt.Errorf("rysh command failed")
	}
	return nil
}

// RyshCommandResult is RyshCommand without the printing: it runs a "##" system
// command and hands back the daemon's raw response so the caller decides what
// to do with the output, the OK flag and the error text.
//
// `rysh exec` needs this to render --json, and to keep "the command failed"
// (resp.OK == false) distinct from "we could not ask" (a transport error) —
// the two mean different things to a script and want different exit codes.
func RyshCommandResult(store *session.Store, sessionName, tabID, paneID, command string, from ...string) (*msg.MsgCLIResponse, error) {
	return ryshCommandResult(store, sessionName, &msg.MsgCLIRyshCommand{TabID: tabID, PaneID: paneID, Command: command, From: firstOf(from)})
}

func firstOf(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

// RyshCommandQuiet is RyshCommandResult for a PROGRAM's ## command: the daemon
// runs it without echoing the line into the target pane's shell view or
// appending it to the pane's histories (MsgCLIRyshCommand.Quiet). Use it for
// anything an agent or a polling loop issues — with no pane given the target
// is the human's active pane, and with dozens of agents the echoes and the
// layout refresh each history append forces are what made a busy session's
// claude pane flip to its shell view.
func RyshCommandQuiet(store *session.Store, sessionName, tabID, paneID, command string, from ...string) (*msg.MsgCLIResponse, error) {
	return ryshCommandResult(store, sessionName, &msg.MsgCLIRyshCommand{TabID: tabID, PaneID: paneID, Command: command, Quiet: true, From: firstOf(from)})
}

func ryshCommandResult(store *session.Store, sessionName string, req *msg.MsgCLIRyshCommand) (*msg.MsgCLIResponse, error) {
	c, err := connect(store, sessionName)
	if err != nil {
		return nil, err
	}
	defer c.Close()

	return cliRequest(c, req)
}

// CronApply sends an edited cron job Input to a running session — the
// non-interactive half of `##cron edit <name>`, invoked by `rysh cron apply`
// after $EDITOR exits successfully on the temp file `##cron edit` created.
func CronApply(store *session.Store, sessionName, jobName, input string) (*msg.MsgCLIResponse, error) {
	c, err := connect(store, sessionName)
	if err != nil {
		return nil, err
	}
	defer c.Close()

	return cliRequest(c, &msg.MsgCLICronApply{
		JobName: jobName,
		Input:   input,
	})
}

// ---------------------------------------------------------------------------
// Send input command
// ---------------------------------------------------------------------------

// PaneSendInput sends input (shell command or AI prompt) to a pane in a
// running or detached session. If paneID is empty, the input is sent to the
// active pane via the workspace inbox. If paneID is specified, the pane is
// probed and the input is delivered directly to its inbox as a
// MsgPaneExecShell or MsgPaneExecPrompt (the PaneActor does not handle
// MsgSubmitInput directly; that conversion is done by PaneGroupActor in the
// normal routing chain). A pane that does not answer, or --mode prompt to a
// pane running claude or another program, is an error (sendToPane).
func PaneSendInput(store *session.Store, sessionName, paneID, text, mode string) error {
	c, err := connect(store, sessionName)
	if err != nil {
		return err
	}
	defer c.Close()

	if paneID != "" {
		// Probe first, then the pane's own inbox (see sendToPane).
		err = sendToPane(c, paneID, text, mode)
		if err != nil {
			return err
		}
	} else {
		// Send to workspace inbox → routes through the actor hierarchy
		// (Workspace → Tab → Lane → PaneGroup → Pane) which handles
		// mode detection and message conversion.
		err = c.Send(SubmitInputMessage(text, mode))
	}
	if err != nil {
		return fmt.Errorf("send input: %w", err)
	}

	if paneID != "" {
		fmt.Printf("sent to pane %s\n", paneID)
	} else {
		fmt.Println("sent to active pane")
	}
	return nil
}

// paneBus is the part of *Client that sendToPane needs (a fake in tests).
type paneBus interface {
	RequestFromSubject(subject string, message interface{}, timeout time.Duration) (interface{}, error)
	SendToSubject(subject string, message interface{}) error
}

// sendPaneProbeTimeout matches the ansa router's liveness probe.
const sendPaneProbeTimeout = 2 * time.Second

// sendToPane publishes one line of input to a pane's inbox, but only after
// the pane answers a snapshot request. The inbox is fire-and-forget, so
// without the probe a wrong id, a short id or a pane that has exited all
// printed "sent" (founder-tools Sprint 1 #4).
//
// --mode prompt to a pane running a program (claude, codex, vim …) is refused:
// MsgPaneExecPrompt drives rysh's own LLM and never reaches that program
// (F-25, see ansaDeliverToInbox). `rysh ansa send` types into the pane, which
// does reach it. sendToPane does not type itself: typing clears whatever a
// human has in the composer, and `rysh send` never did that.
func sendToPane(c paneBus, paneID, text, mode string) error {
	reply, err := c.RequestFromSubject(msg.T("pane", paneID, "snapshot"),
		&msg.MsgGetPaneSnapshot{LayoutOnly: true}, sendPaneProbeTimeout)
	if err != nil {
		return fmt.Errorf("pane %s did not answer (a full pane id is needed; the pane may have exited); nothing was sent: %w", paneID, err)
	}
	program := ""
	if snap, ok := reply.(*msg.MsgPaneSnapshotReply); ok {
		program = strings.TrimSpace(snap.Snapshot.Program)
	}
	if mode == "prompt" && program != "" {
		return fmt.Errorf("pane %s is running %s: --mode prompt goes to rysh's own model and never reaches %s, so nothing was sent; use: rysh ansa send %s -- <text>", paneID, program, program, paneID)
	}
	if err := c.SendToSubject(msg.T("pane", paneID, "inbox"), paneExecMessage(text, mode)); err != nil {
		return fmt.Errorf("send input: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Pipeline commands
// ---------------------------------------------------------------------------

// PipelineList lists pipeline state for all tabs.
func PipelineList(store *session.Store, sessionName string) error {
	c, err := connect(store, sessionName)
	if err != nil {
		return err
	}
	defer c.Close()

	snap, err := getSnapshot(c)
	if err != nil {
		return err
	}

	fmt.Println("PIPELINES")
	fmt.Println(strings.Repeat("-", 80))
	for _, tab := range snap.Tabs {
		status := "disabled"
		if tab.PipelineEnabled {
			status = "enabled"
			if tab.PipelineActive {
				status = "active"
			}
		}
		name := tab.PipelineName
		if name == "" {
			name = "no-pipeline"
		}
		fmt.Printf("  tab %-16s  id=%s  pipeline=%s  status=%s\n",
			tab.Title, tab.ID, name, status)
	}
	return nil
}

// PipelineEnable enables pipeline mode for a tab.
func PipelineEnable(store *session.Store, sessionName, tabID string) error {
	c, err := connect(store, sessionName)
	if err != nil {
		return err
	}
	defer c.Close()

	resp, err := cliRequest(c, &msg.MsgCLIPipelineEnable{TabID: tabID})
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("enable pipeline: %s", resp.Error)
	}
	fmt.Println("pipeline enabled")
	return nil
}

// PipelineDisable disables pipeline mode for a tab.
func PipelineDisable(store *session.Store, sessionName, tabID string) error {
	c, err := connect(store, sessionName)
	if err != nil {
		return err
	}
	defer c.Close()

	resp, err := cliRequest(c, &msg.MsgCLIPipelineDisable{TabID: tabID})
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("disable pipeline: %s", resp.Error)
	}
	fmt.Println("pipeline disabled")
	return nil
}

// ---------------------------------------------------------------------------
// agents-board
// ---------------------------------------------------------------------------

// BoardPost posts one message to the agents board on behalf of a named pane.
//
// This is deliberately NOT RyshCommandResult with a "board post" body. That
// path resolves and FOCUSES the target pane and echoes the command line into
// its output buffers before dispatching, which is fine for a human typing
// ##board into their own pane and unacceptable for an agent posting a
// milestone: with dozens of agents posting, focus would jump under the human's
// hands and every post would land in some pane's scrollback. MsgCLIBoardPost
// reaches the workspace's board handler directly and does neither.
//
// asPaneID is required and is not inferred: a post names its poster.
//
// There is no envelope, fleet, role or unit parameter by founder ruling (gate
// 4): a board post is chat — who spoke, under which thread — and fleet routing
// is a separate concern that does not enter this schema.
// boardID names the board; "" lets the daemon resolve it from the poster's
// pane, which is what every pre-028 caller does.
func BoardPost(store *session.Store, sessionName, asPaneID, kind, threadID, boardID, text string) (*msg.MsgCLIResponse, error) {
	c, err := connect(store, sessionName)
	if err != nil {
		return nil, err
	}
	defer c.Close()

	return cliRequest(c, &msg.MsgCLIBoardPost{
		AsPaneID: asPaneID,
		Kind:     kind,
		Text:     text,
		ThreadID: threadID,
		Board:    boardID,
	})
}

// BoardSendRequest sends a fully-formed MsgCLIBoardPost — the door for the
// design-050 kinds (cmd, ack), whose extra fields BoardPost's positional
// signature does not carry. Same silent agent door, same reply.
func BoardSendRequest(store *session.Store, sessionName string, req *msg.MsgCLIBoardPost) (*msg.MsgCLIResponse, error) {
	c, err := connect(store, sessionName)
	if err != nil {
		return nil, err
	}
	defer c.Close()

	return cliRequest(c, req)
}

// BoardResolve asks the workspace for a pane's full uuid (resp.ID) and the
// board it posts to (resp.Output), without focusing or echoing into it.
func BoardResolve(store *session.Store, sessionName, asPaneID string) (*msg.MsgCLIResponse, error) {
	c, err := connect(store, sessionName)
	if err != nil {
		return nil, err
	}
	defer c.Close()

	return cliRequest(c, &msg.MsgCLIBoardResolve{AsPaneID: asPaneID})
}

// BoardCaps asks the running daemon which board capabilities it has (design
// 051). An older daemon answers with none.
func BoardCaps(store *session.Store, sessionName, asPaneID string) ([]string, error) {
	c, err := connect(store, sessionName)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	resp, err := cliRequest(c, &msg.MsgCLIBoardResolve{AsPaneID: asPaneID, WantCaps: true})
	if err != nil {
		return nil, err
	}
	if !resp.OK {
		return nil, fmt.Errorf("%s", resp.Error)
	}
	for _, line := range strings.Split(resp.Output, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "caps:"); ok {
			return strings.Fields(rest), nil
		}
	}
	return nil, nil
}

// boardQueryTimeout bounds a board read.
//
// Deliberately not defaultTimeout (30s) and deliberately not the TUI's 400ms
// liveness budget. A read is a one-shot command a human or an agent is waiting
// on, and the recorder answers it from memory — so anything approaching a
// second means it is not coming. 5s leaves room for a 5000-post board to
// marshal on a loaded machine without making a missing recorder feel like a
// hang. A missing recorder is usually instant anyway: NATS answers a request
// with no subscriber with ErrNoResponders rather than waiting out the timeout.
const boardQueryTimeout = 5 * time.Second

// BoardTail asks the session's recorder what is on the agents board.
//
// It ASKS ABLA over msg.BoardQuerySubject; it does not open the board's KV
// bucket. That is the whole point of the read path and it is not an
// implementation detail — see internal/board/query.go and F-23, where a second
// call site deriving the bucket name read an empty board and reported it as a
// quiet one.
//
// A recorder that does not answer comes back as board.ErrNoRecorder with a NIL
// reply. Callers must branch on it: "nobody answered" is not "nothing was
// posted", and the whole value of this command depends on not conflating them.
// boardID names which board to read; "" is the session board (design 028).
func BoardTail(store *session.Store, sessionName, boardID string, q board.Query) (*board.QueryReply, error) {
	c, err := connect(store, sessionName)
	if err != nil {
		return nil, err
	}
	defer c.Close()

	return board.Ask(c.nc, boardID, q, boardQueryTimeout)
}

// BoardFlowPanes lists the session's agent panes as the flow model takes them
// (design 052): ids, names and meta from one workspace snapshot.
func BoardFlowPanes(store *session.Store, sessionName string) ([]board.FlowPane, error) {
	c, err := connect(store, sessionName)
	if err != nil {
		return nil, err
	}
	defer c.Close()

	snap, err := getSnapshot(c)
	if err != nil {
		return nil, err
	}
	return board.FlowPanesFromSnapshot(snap), nil
}

// ---------------------------------------------------------------------------
// Fleet registry (design 028 §6.5)
// ---------------------------------------------------------------------------

// fleetTimeout bounds a registry round trip. Same budget and same reasoning as
// boardQueryTimeout: the registry answers from memory, so anything approaching
// a second means it is not coming.
const fleetTimeout = 5 * time.Second

// FleetList asks the session's registry which fleets exist. name selects one;
// empty lists all.
//
// It ASKS THE REGISTRY ACTOR and never opens its KV bucket, which is the rule
// the board's read path already established — a second call site that derives a
// bucket name is how F-23 happened, and it failed while looking healthy.
//
// A registry that does not answer comes back as fleet.ErrNoRegistry with a NIL
// reply. Callers must branch on it: "nobody answered" is not "no fleets exist".
func FleetList(store *session.Store, sessionName, name string) (*fleet.Reply, error) {
	c, err := connect(store, sessionName)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return fleet.Ask(c.nc, fleet.Query{Name: name}, fleetTimeout)
}

// FleetBoard reads the session-wide fleet board's rows (design 030 §9.2, W2).
// Read-only; the answer comes from the FleetBoardActor, not from any board.
func FleetBoard(store *session.Store, sessionName string) (*fleetboard.Reply, error) {
	c, err := connect(store, sessionName)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return fleetboard.Ask(c.nc, fleetTimeout)
}

// FleetUpdate writes to the registry: register, forget, state, membership.
//
// The reply is returned even when the registry REFUSED, so a caller can print
// what was wrong rather than a generic failure — `fleetctl` registers a fleet
// and immediately puts agents in it, and "why" is the difference between
// retrying and stopping.
func FleetUpdate(store *session.Store, sessionName string, u fleet.Update) (*fleet.UpdateReply, error) {
	c, err := connect(store, sessionName)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return fleet.Send(c.nc, u, fleetTimeout)
}

// ---------------------------------------------------------------------------
// ANSA — the session router
// ---------------------------------------------------------------------------

// AnsaSend routes a message to another pane through ANSA.
//
// Deliberately NOT RyshCommandResult with an "ansa send" body: that path
// focuses the target pane and echoes the command line into its output buffers.
// For a control channel carrying work orders between dozens of agents, both are
// disqualifying — routing must not move the human's cursor.
//
// to may be a pane id or an @given-name; it is resolved at the daemon edge, and
// an ambiguous name comes back as a refusal listing the candidate ids rather
// than as a guess.
func AnsaSend(store *session.Store, sessionName, asPaneID, to, mode, text string) (*msg.MsgCLIResponse, error) {
	return ansaSend(store, sessionName, &msg.MsgCLIAnsaSend{AsPaneID: asPaneID, To: to, Mode: mode, Text: text})
}

func ansaSend(store *session.Store, sessionName string, m *msg.MsgCLIAnsaSend) (*msg.MsgCLIResponse, error) {
	c, err := connect(store, sessionName)
	if err != nil {
		return nil, err
	}
	defer c.Close()

	return cliRequest(c, m)
}

// AnsaHung asks the daemon whether the claude in a pane is hung
// (`rysh ansa hung`). Read-only: the daemon reads transcript file times and
// the screen, never transcript content (D-67 (a)). Exactly one of to,
// claudeSession and all.
func AnsaHung(store *session.Store, sessionName, to, claudeSession string, all bool, minutes int) (*msg.MsgCLIResponse, error) {
	c, err := connect(store, sessionName)
	if err != nil {
		return nil, err
	}
	defer c.Close()

	return cliRequest(c, &msg.MsgCLIAnsaHung{
		To:            to,
		ClaudeSession: claudeSession,
		All:           all,
		Minutes:       minutes,
	})
}

// AnsaKeys presses named keys in ONE pane through ANSA (`rysh ansa keys`).
// to is a pane id or @given-name; claudeSession addresses the pane by its
// claude.session_id meta instead. Exactly one of the two. The daemon maps the
// key names to bytes and applies the guard; see internal/actors/ansa_keys.go.
func AnsaKeys(store *session.Store, sessionName, asPaneID, to, claudeSession string, keys []string, force bool) (*msg.MsgCLIResponse, error) {
	c, err := connect(store, sessionName)
	if err != nil {
		return nil, err
	}
	defer c.Close()

	return cliRequest(c, &msg.MsgCLIAnsaKeys{
		AsPaneID:      asPaneID,
		To:            to,
		ClaudeSession: claudeSession,
		Keys:          keys,
		Force:         force,
	})
}
