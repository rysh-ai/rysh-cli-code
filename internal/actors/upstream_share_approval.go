// SPDX-License-Identifier: Apache-2.0

package actors

// CHROME b A1 (root out/web-chrome-b-design.md amendment A1): a shared pane's tool approvals reach the share's
// owner on rysh.ai. For each shared pane the upstream subscribes the LOCAL pane.<id>.approval.request and
// .response and publishes one small payload per event on ws.<ws>.share.<sid>.approval:
//
//	{"kind":"request", "pane_id", "request_id", "approval_type", "description"}   description at most 2000 runes
//	{"kind":"resolved", "pane_id", "request_id"}                                   answered or withdrawn anywhere
//
// Nothing else of the request goes out (no diff, choices, orchestrator or tool call id), and nothing of the
// answer (no decision, no reason). The server forwards it to the share's owner only; the answer comes back
// through the relay route (WEB-FULL a), not this subject.

import (
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// maxShareApprovalRunes bounds the description that leaves the machine.
const maxShareApprovalRunes = 2000

// forwardApprovalMsg carries one ready payload from a NATS callback to the actor thread (the callback must not
// touch u.remoteNC).
type forwardApprovalMsg struct {
	Payload []byte
}

// shareApprovalPayload turns a local approval request or response envelope into the share payload.
func shareApprovalPayload(codecs *msg.CodecRegistry, paneID string, data []byte) ([]byte, bool) {
	if paneID == "" || codecs == nil {
		return nil, false
	}
	var env msg.NATSEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, false
	}
	decoded, err := codecs.Decode(env.TypeTag, env.Payload)
	if err != nil {
		return nil, false
	}
	var v any
	switch m := decoded.(type) {
	case *msg.MsgApprovalRequest:
		if m.RequestID == "" {
			return nil, false
		}
		desc := []rune(m.Description)
		if len(desc) > maxShareApprovalRunes {
			desc = desc[:maxShareApprovalRunes]
		}
		v = struct {
			Kind         string `json:"kind"`
			PaneID       string `json:"pane_id"`
			RequestID    string `json:"request_id"`
			ApprovalType string `json:"approval_type"`
			Description  string `json:"description"`
		}{"request", paneID, m.RequestID, string(m.Type), string(desc)}
	case *msg.MsgApprovalResponse:
		if m.RequestID == "" {
			return nil, false
		}
		v = struct {
			Kind      string `json:"kind"`
			PaneID    string `json:"pane_id"`
			RequestID string `json:"request_id"`
		}{"resolved", paneID, m.RequestID}
	default:
		return nil, false
	}
	out, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	return out, true
}

// shareApprovalLocalSubjects are the local subjects of one shared pane's approvals.
func shareApprovalLocalSubjects(paneID string) []string {
	return []string{msg.T("pane", paneID, "approval", "request"), msg.T("pane", paneID, "approval", "response")}
}

// shareApprovalSubject is the share's remote approval subject.
func (u *UpstreamShareActor) shareApprovalSubject() string {
	return fmt.Sprintf("ws.%s.share.%s.approval", u.workspace, u.shareID)
}

// subscribePaneApprovals subscribes one shared pane's local approval subjects; called next to
// subscribePaneConversation, under the same duplicate guard.
func (u *UpstreamShareActor) subscribePaneApprovals(paneID string) {
	if u.localNC == nil || paneID == "" {
		return
	}
	codecs := u.pub.Codecs()
	for _, subject := range shareApprovalLocalSubjects(paneID) {
		sub, err := u.localNC.Subscribe(subject, func(nMsg *nats.Msg) {
			if payload, ok := shareApprovalPayload(codecs, paneID, nMsg.Data); ok {
				u.actorSystem.Root.Send(u.selfPID, &forwardApprovalMsg{Payload: payload})
			}
		})
		if err != nil {
			slog.Error("upstream-share: subscribe approvals failed", "pane", paneID, "err", err)
			continue
		}
		u.convSubs = append(u.convSubs, sub)
	}
}

// forwardApprovalToRemote publishes one payload on the share's approval subject (actor thread only).
func (u *UpstreamShareActor) forwardApprovalToRemote(payload []byte) {
	if u.remoteNC == nil || !u.connected {
		return
	}
	if err := u.remoteNC.Publish(u.shareApprovalSubject(), payload); err != nil {
		slog.Warn("upstream-share: publish approval failed", "shareID", u.shareID, "err", err)
	}
	_ = u.remoteNC.Flush()
}
