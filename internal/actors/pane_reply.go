// SPDX-License-Identifier: Apache-2.0

package actors

// pane_reply.go — PWA row C2 (0.2.21; rysh-server docs/pwa-push-api.md): a
// reply typed on the user's phone comes back through the server, on this
// daemon's own literal subject ws.<ws>.pane_reply.<daemon_id> (server-written,
// readable only with this daemon's key). It is typed into the pane as
// literal input plus Enter, only while the pane needs you now and only
// against the pane's current wait (notify_id, opened by the S3 push in
// needsyou.AccountPushSink). The text is never logged.

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/gateway"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/needsyou"
)

var (
	replyDaemonID  = regexp.MustCompile(`^[0-9a-f]{32}$`)
	replyWorkspace = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
)

// paneReplySubject is ws.<ws>.pane_reply.<daemon_id>, or false unless both
// parts are one literal token (never a wildcard; the id server-minted).
func paneReplySubject(workspace, daemonID string) (string, bool) {
	if !replyWorkspace.MatchString(workspace) || !replyDaemonID.MatchString(daemonID) {
		return "", false
	}
	return "ws." + workspace + ".pane_reply." + daemonID, true
}

// paneReply is what S4 publishes.
type paneReply struct {
	PaneID    string `json:"pane_id"`
	Text      string `json:"text"`
	RequestID string `json:"request_id"`
	NotifyID  string `json:"notify_id"`
	UserID    string `json:"user_id"`
}

// maxSeenReplies bounds the request ids remembered for dedupe.
const maxSeenReplies = 1024

// paneReplyRunner holds the subscription that applies phone replies.
type paneReplyRunner struct {
	sub      *nats.Subscription
	stopOnce sync.Once

	mu   sync.Mutex
	seen map[string]bool
	ring []string
}

// startPaneReplyRunner subscribes to this daemon's reply subject on up. A
// reply is typed into its pane (via pub) when needsYou(pane) holds and its
// notify_id is the pane's current wait in waits.
func startPaneReplyRunner(pub *msg.NATSPublisher, up *nats.Conn, workspace, daemonID string, waits *needsyou.Waits, needsYou func(pane string) bool) (*paneReplyRunner, error) {
	subject, ok := paneReplySubject(workspace, daemonID)
	if !ok {
		return nil, errors.New("pane replies: no literal reply subject for this daemon")
	}
	r := &paneReplyRunner{seen: map[string]bool{}}
	sub, err := up.Subscribe(subject, func(m *nats.Msg) {
		var rep paneReply
		if json.Unmarshal(m.Data, &rep) != nil || rep.PaneID == "" || rep.RequestID == "" {
			return
		}
		if !r.first(rep.RequestID) {
			return
		}
		drop := func(why string) {
			slog.Info("pane replies: dropped", "request_id", rep.RequestID, "pane_id", rep.PaneID, "why", why)
		}
		switch {
		case !needsyou.ValidReplyText(rep.Text):
			drop("text not allowed")
		case !needsYou(rep.PaneID):
			drop("the pane no longer needs you")
		case !waits.Take(rep.PaneID, rep.NotifyID):
			drop("not the pane's current wait")
		default:
			_ = pub.Send(msg.T("pane", rep.PaneID, "rawinput"), &msg.MsgRawKeyInput{PaneID: rep.PaneID, Data: []byte(rep.Text + "\r")})
			slog.Info("pane replies: applied", "request_id", rep.RequestID, "pane_id", rep.PaneID, "user_id", rep.UserID)
		}
	})
	if err != nil {
		return nil, err
	}
	_ = up.Flush()
	r.sub = sub
	return r, nil
}

// first reports whether requestID is new (and remembers it).
func (r *paneReplyRunner) first(requestID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen[requestID] {
		return false
	}
	r.seen[requestID] = true
	r.ring = append(r.ring, requestID)
	if len(r.ring) > maxSeenReplies {
		delete(r.seen, r.ring[0])
		r.ring = r.ring[1:]
	}
	return true
}

// Stop drops the subscription.
func (r *paneReplyRunner) Stop() {
	if r == nil {
		return
	}
	r.stopOnce.Do(func() {
		if r.sub != nil {
			_ = r.sub.Unsubscribe()
		}
	})
}

// paneRepliesStartedMsg hands a started runner to the mailbox, which owns it.
type paneRepliesStartedMsg struct {
	runner *paneReplyRunner
	conn   *nats.Conn
}

// paneNeedsYouReq asks the mailbox whether a pane needs you now.
type paneNeedsYouReq struct{ paneID string }

// startPaneReplies brings C2 up: only with notify.needs_you.push: rysh, an
// upstream block and a server-minted daemon id. The id and the dial happen
// off the mailbox; needs-you is read through the mailbox.
func (w *WorkspaceActor) startPaneReplies() {
	if w.paneReplies != nil || w.cfg.NotifyNeedsYou.Push != "rysh" || !w.cfg.Upstream.Enabled || w.pub == nil {
		return
	}
	up := w.cfg.Upstream
	ryshDir, session, fallback := w.cfg.RyshDir, w.currentSessionName(), w.ledgerDaemonID()
	pub := w.pub
	self, system := w.selfPID, w.actorSystem
	if self == nil || system == nil {
		return
	}
	go func() {
		id, minted := gateway.DaemonIDMinted(context.Background(), up, ryshDir, session, fallback)
		if !minted {
			slog.Info("pane replies: no server-minted daemon id; phone replies are off")
			return
		}
		conn, err := dialUpstream(up, "rysh-pane-replies-"+session)
		if err != nil {
			slog.Info("pane replies: no upstream connection; phone replies are off", "err", err)
			return
		}
		needsYou := func(pane string) bool {
			res, err := system.Root.RequestFuture(self, &paneNeedsYouReq{paneID: pane}, 2*time.Second).Result()
			ok, _ := res.(bool)
			return err == nil && ok
		}
		r, err := startPaneReplyRunner(pub, conn, up.WorkspaceName(), id, needsyou.DaemonWaits(), needsYou)
		if err != nil {
			conn.Close()
			slog.Info("pane replies: not started", "err", err)
			return
		}
		system.Root.Send(self, &paneRepliesStartedMsg{runner: r, conn: conn})
	}()
}

func (w *WorkspaceActor) adoptPaneReplies(m *paneRepliesStartedMsg) {
	if w.paneReplies != nil || w.shuttingDown {
		m.runner.Stop()
		m.conn.Close()
		return
	}
	w.paneReplies, w.paneRepliesConn = m.runner, m.conn
}

func (w *WorkspaceActor) stopPaneReplies() {
	w.paneReplies.Stop()
	if w.paneRepliesConn != nil {
		w.paneRepliesConn.Close()
	}
	w.paneReplies, w.paneRepliesConn = nil, nil
}

// paneNeedsYouNow reports whether paneID's attention is needs-you.
func (w *WorkspaceActor) paneNeedsYouNow(paneID string) bool {
	p := w.findPaneSnapshot(paneID)
	if p == nil {
		return false
	}
	_, ok := domain.PaneNeedsYou(p.Meta)
	return ok
}
