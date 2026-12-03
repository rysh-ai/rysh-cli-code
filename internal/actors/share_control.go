// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/upstream"
)

// SC-C4 part C (out/sc-c4-part-c.md; security-lead ledger 436): one person in
// control of a control share. The sharer gives control with
// `##share control <user-id>`; the controller hands it back with
// `##share control back`. The server decides who may (only the sharer gives,
// the controller hands back only to the sharer) and answers 403 otherwise.

type shareControlPost func(config.Config, string, string) (upstream.ShareControlResult, error)
type sharePresenceFetch func(config.Config, string) (upstream.SharePresence, error)

// The seams the ##share handler calls; tests replace them.
var (
	postShareControl   shareControlPost   = upstream.PostShareControl
	fetchSharePresence sharePresenceFetch = upstream.FetchSharePresence
)

// runShareControl runs `##share control <user-id>|back [--share <id>]`: own
// are the shares this session made, mirrored the ones it watches.
func runShareControl(cfg config.Config, args, own, mirrored []string, post shareControlPost, fetch sharePresenceFetch) (string, error) {
	pick, rest := extractShareFlag(args, "--share")
	if len(rest) != 1 {
		return "", fmt.Errorf("usage: ##share control <user-id> [--share <id>] | ##share control back [--share <id>]")
	}
	target := rest[0]
	if target == "back" {
		share, err := chooseShare(pick, mirrored, "you are not mirroring a share", "you are not mirroring share %s")
		if err != nil {
			return "", err
		}
		p, err := fetch(cfg, share)
		if err != nil {
			return "", err
		}
		if p.SharerUserID == "" {
			return "", fmt.Errorf("share %s: the server did not say who its sharer is; nothing was sent", share)
		}
		res, err := post(cfg, share, p.SharerUserID)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("control of share %s is back with its sharer (%s)", share, res.ControllerUserID), nil
	}
	share, err := chooseShare(pick, own, "no share of yours is active", "%s is not one of your shares")
	if err != nil {
		return "", err
	}
	res, err := post(cfg, share, target)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("control of share %s is now with %s", share, res.ControllerUserID), nil
}

// chooseShare is --share when it is one of ids, else the only id.
func chooseShare(pick string, ids []string, none, notIn string) (string, error) {
	if pick != "" {
		if !slices.Contains(ids, pick) {
			return "", fmt.Errorf(notIn, pick)
		}
		return pick, nil
	}
	switch len(ids) {
	case 0:
		return "", fmt.Errorf("%s", none)
	case 1:
		return ids[0], nil
	}
	return "", fmt.Errorf("more than one share (%s): name one with --share <id>", strings.Join(ids, ", "))
}

// ownShareIDs and mirroredShareIDs list this session's shares for ##share control.
func (w *WorkspaceActor) ownShareIDs() []string {
	var ids []string
	for _, rec := range w.shareRecords {
		if rec.ShareID != "" {
			ids = append(ids, rec.ShareID)
		}
	}
	slices.Sort(ids)
	return ids
}

func (w *WorkspaceActor) mirroredShareIDs() []string {
	var ids []string
	for _, mt := range w.mirrorTabs {
		if mt.shareID != "" && mt.host == "" { // a remote-host tab is not a share
			ids = append(ids, mt.shareID)
		}
	}
	slices.Sort(ids)
	return ids
}

// SC-C4 part C (C3): follow. A viewer that follows moves its OWN view to
// the sharer's focus; it never changes anything on the sharer's side.

// applyFollowFocus moves mt's focused pane to paneID when mt follows and the
// pane is one of the mirror's; reports whether the view moved.
func applyFollowFocus(mt *mirrorTab, paneID string) bool {
	if mt == nil || !mt.following || paneID == "" || paneID == mt.focusedPaneID || !mirrorHasPane(mt, paneID) {
		return false
	}
	mt.focusedPaneID = paneID
	return true
}

// mirrorHasPane reports whether paneID is in the mirror's last layout.
func mirrorHasPane(mt *mirrorTab, paneID string) bool {
	for _, lane := range mt.snap.Lanes {
		for _, g := range lane.PaneGroups {
			for _, p := range g.Panes {
				if p.ID == paneID {
					return true
				}
			}
		}
	}
	return false
}

// buildWatchPayload is the viewer's watch heartbeat on .subscriber; surface
// and following feed the share's presence (SC-C4 A/C).
func buildWatchPayload(shareID, subscriberID string, ids, focus []string, following bool) map[string]interface{} {
	return map[string]interface{}{
		"action":         "watch",
		"share_id":       shareID,
		"subscriber_id":  subscriberID,
		"pane_ids":       ids,
		"focus_pane_ids": focus,
		"surface":        "cli",
		"following":      following,
	}
}

// runUpstreamFollow parses `##upstream follow on|off [--share <id>]`.
func runUpstreamFollow(args, mirrored []string) (string, bool, error) {
	pick, rest := extractShareFlag(args, "--share")
	if len(rest) != 1 || (rest[0] != "on" && rest[0] != "off") {
		return "", false, fmt.Errorf("usage: ##upstream follow on|off [--share <id>]")
	}
	share, err := chooseShare(pick, mirrored, "you are not mirroring a share", "you are not mirroring share %s")
	if err != nil {
		return "", false, err
	}
	return share, rest[0] == "on", nil
}

// decodeShareFocus reads {pane_id} off a .focus message.
func decodeShareFocus(data []byte) (string, bool) {
	var m struct {
		PaneID string `json:"pane_id"`
	}
	if err := json.Unmarshal(data, &m); err != nil || m.PaneID == "" {
		return "", false
	}
	return m.PaneID, true
}

// SC-C4 part C (C4): the desktop header names a pane; the workspace finds
// its share and acts (out/sc-c4-part-c.md).

// resolveSharePane: a mirror pane names its share, which must be one I
// mirror; a local pane belongs to one of my own shares (own maps pane ->
// share). mine says it is my own share.
func resolveSharePane(paneID string, mirrored []string, own map[string]string) (string, bool, bool) {
	if share, _ := parseMirrorPaneID(paneID); share != "" {
		if !slices.Contains(mirrored, share) {
			return "", false, false
		}
		return share, false, true
	}
	if share, ok := own[paneID]; ok && share != "" {
		return share, true, true
	}
	return "", false, false
}

// shareControlReply turns a control result into the reply, keeping the
// server's code and words.
func shareControlReply(res upstream.ShareControlResult, err error) msg.MsgShareControlReply {
	if err == nil {
		return msg.MsgShareControlReply{ControllerUserID: res.ControllerUserID}
	}
	var ce *upstream.ShareControlError
	if errors.As(err, &ce) {
		return msg.MsgShareControlReply{Code: ce.Code(), Error: ce.Error()}
	}
	return msg.MsgShareControlReply{Code: "error", Error: err.Error()}
}

// ownShareOfPane maps paneID to the share of mine that holds it (the pane
// itself, its group, lane or tab), or nothing.
func (w *WorkspaceActor) ownShareOfPane(paneID string) map[string]string {
	tab, lane, group := w.locatePane(paneID)
	if tab == nil {
		return nil
	}
	ids := []string{paneID}
	if group != nil {
		ids = append(ids, group.ID)
	}
	if lane != nil {
		ids = append(ids, lane.ID)
	}
	ids = append(ids, tab.id)
	for _, id := range ids {
		if rec, ok := w.shareRecords[id]; ok && rec.ShareID != "" {
			return map[string]string{paneID: rec.ShareID}
		}
	}
	return nil
}

// handleShareControlRequest answers the desktop's share_control: the share is
// resolved here, the server call runs off the mailbox.
func (w *WorkspaceActor) handleShareControlRequest(req *msg.MsgShareControlRequest, env *msg.RequestEnvelope) {
	share, _, ok := resolveSharePane(req.PaneID, w.mirroredShareIDs(), w.ownShareOfPane(req.PaneID))
	if !ok {
		_ = env.Reply(&msg.MsgShareControlReply{Code: "not_found", Error: "that pane is not in a share you made or mirror"})
		return
	}
	cfg, to := w.cfg, req.ToUserID
	go func() {
		res, err := postShareControl(cfg, share, to)
		r := shareControlReply(res, err)
		_ = env.Reply(&r)
	}()
}

// shareFollowRequest answers the desktop's share_follow (a mirror only).
func (w *WorkspaceActor) shareFollowRequest(req *msg.MsgShareFollowRequest) *msg.MsgShareFollowReply {
	share, mine, ok := resolveSharePane(req.PaneID, w.mirroredShareIDs(), w.ownShareOfPane(req.PaneID))
	switch {
	case !ok:
		return &msg.MsgShareFollowReply{Code: "not_found", Error: "that pane is not in a share you mirror"}
	case mine:
		return &msg.MsgShareFollowReply{Code: "bad_request", Error: "you are this share's sharer; follow is for viewers"}
	}
	mt := w.mirrorTabByShareID(share)
	mt.following = req.On
	if mt.listenerPID != nil {
		w.system().Root.Send(mt.listenerPID, &msgMirrorFollow{On: req.On})
	}
	return &msg.MsgShareFollowReply{Following: req.On}
}

// publishMirrorPresence tells local clients (the desktop header) a mirror's
// presence, with the mirror pane ids it covers.
func (w *WorkspaceActor) publishMirrorPresence(mt *mirrorTab) {
	if w.pub == nil || mt == nil || len(mt.presence) == 0 {
		return
	}
	var ids []string
	for _, lane := range mt.snap.Lanes {
		for _, g := range lane.PaneGroups {
			for _, p := range g.Panes {
				ids = append(ids, mirrorPaneID(mt.shareID, p.ID))
			}
		}
	}
	_ = w.pub.Send(msg.T("share", "presence"), &msg.MsgSharePresenceEvent{ShareID: mt.shareID, PaneIDs: ids, Presence: mt.presence, MeUserID: mt.meUserID})
}
