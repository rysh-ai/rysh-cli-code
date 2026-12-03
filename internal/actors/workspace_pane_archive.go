// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// ARCH (0.2.22): archive a pane — an agent chat the human is done looking at
// but does not want to lose.
//
//	##pane archive   [--pane <id>] [--json]   hide it, keep it
//	##pane unarchive [--pane <id>] [--json]   bring it back
//	##pane archived  [--json]                 what is archived
//
// Archived is the pane's `pane.archived` meta (the time it was archived) plus
// the persisted Hidden flag. Nothing is deleted: the pane keeps its PTY, its
// program and every meta key, so its agent resumes into the same conversation.
// `##pane list` leaves it out, the restart sweep does not resume it
// (resumableAgentPane), and unarchive re-arms that sweep for an agent the
// sweep skipped across a restart.

const metaPaneArchived = "pane.archived"

// paneArchiveResumeDelay lets the cleared meta reach the pane before the
// sweep reads it.
const paneArchiveResumeDelay = time.Second

type paneArchiveResult struct {
	ID         string `json:"id"`
	Archived   bool   `json:"archived"`
	ArchivedAt string `json:"archived_at,omitempty"`
}

func paneArchived(p domain.PaneSnapshot) bool {
	return strings.TrimSpace(p.Meta[metaPaneArchived]) != ""
}

func (w *WorkspaceActor) handlePaneArchiveCommand(out *strings.Builder, paneID string, args []string, archive bool) {
	verb := "unarchive"
	if archive {
		verb = "archive"
	}
	args, asJSON := extractBoolArg(args, "--json")
	rest, ref := splitPaneTarget(args, paneID)
	if len(rest) > 0 {
		ryshWriter(out).UsageLine("##pane " + verb + " [--pane <id>] [--json]")
		w.failRyshUsage("usage: ##pane %s [--pane <id>] [--json]", verb)
		return
	}
	target := ref
	if ref != "" && ref != paneID {
		target = w.resolvePaneID(ref)
	}
	var ps *domain.PaneSnapshot
	if target != "" {
		ps = w.paneSnapshotByID(target)
	}
	if ps == nil {
		if ref == "" {
			ref = "(no active pane)"
		}
		fmt.Fprintf(out, "\n[rysh] pane not found: %s\n", ref)
		w.failRysh("pane not found: %s", ref)
		return
	}
	tabID := w.tabOfPane(target)
	res := paneArchiveResult{ID: target}
	if archive {
		if paneArchived(*ps) {
			fmt.Fprintf(out, "\n[rysh] pane %q is already archived\n", target)
			w.failRysh("pane %q is already archived", target)
			return
		}
		res.Archived, res.ArchivedAt = true, time.Now().UTC().Format(time.RFC3339)
		_ = sendPaneMetaAsDaemon(w.pub, target, metaPaneArchived, res.ArchivedAt) // reserved
	} else {
		if !paneArchived(*ps) {
			fmt.Fprintf(out, "\n[rysh] pane %q is not archived\n", target)
			w.failRysh("pane %q is not archived", target)
			return
		}
		_ = sendPaneMetaAsDaemon(w.pub, target, metaPaneArchived, "") // empty deletes
	}
	if tabID != "" {
		_ = w.pub.Send(msg.T("tab", tabID, "inbox"), &msg.MsgTabSetPaneHidden{PaneID: target, Hidden: archive})
	}
	if !archive {
		// An agent the restart sweep skipped while archived comes back now; one
		// still running is left alone (the sweep's probe sees it).
		w.scheduleNativeAgentResume(paneArchiveResumeDelay, 3)
	}
	if asJSON {
		writeJSONLine(out, res)
		return
	}
	if archive {
		fmt.Fprintf(out, "\n[rysh] pane %.8s archived (hidden, kept; ##pane unarchive --pane %s restores it)\n", target, target)
	} else {
		fmt.Fprintf(out, "\n[rysh] pane %.8s restored\n", target)
	}
}

type archivedPane struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Tab        string `json:"tab"`
	Program    string `json:"program,omitempty"`
	ArchivedAt string `json:"archived_at"`
}

func (w *WorkspaceActor) archivedPanes() []archivedPane {
	list := []archivedPane{}
	for _, tab := range w.tabs {
		snap := w.queryTabSnapshot(tab.id)
		if snap == nil {
			continue
		}
		for p := range domain.PanesInTab(snap) {
			if !paneArchived(*p) {
				continue
			}
			name := p.Title
			if p.GivenName != "" {
				name = p.GivenName
			}
			list = append(list, archivedPane{ID: p.ID, Name: name, Tab: tab.id, Program: p.Program, ArchivedAt: p.Meta[metaPaneArchived]})
		}
	}
	return list
}

func (w *WorkspaceActor) cmdPaneArchived(out *strings.Builder, args []string) {
	_, asJSON := extractBoolArg(args, "--json")
	list := w.archivedPanes()
	if asJSON {
		writeJSONLine(out, struct {
			Panes []archivedPane `json:"panes"`
		}{list})
		return
	}
	fmt.Fprintf(out, "\n[rysh] archived panes (%d)\n", len(list))
	ryshWriter(out).Rule()
	if len(list) == 0 {
		fmt.Fprintf(out, "  (none — ##pane archive --pane <id> hides one)\n")
	}
	for _, p := range list {
		fmt.Fprintf(out, "  %-20s  id=%-36s  archived %s\n", p.Name, p.ID, p.ArchivedAt)
	}
	ryshWriter(out).Rule()
}
