// SPDX-License-Identifier: Apache-2.0

package actors

// team_approvals.go — T1b team approvals, the daemon half, wired (contract
// out/cli-core-t1b-contract.md; security-lead ledger 370). The decisions live
// in internal/teamapprove; this file only moves messages:
//
//   - local pane.<id>.approval.request -> Bridge.Request (one POST, if the
//     policy allows it);
//   - the daemon's own literal ws.<ws>.approvals.answer.<daemon_id> on the
//     upstream connection -> Bridge.Remote -> pane.<id>.approval.response,
//     which the local gate reads like any other answer;
//   - local pane.<id>.approval.response -> Bridge.Local (close upstream);
//   - a sweep closes requests whose gate timed out.
//
// The daemon never publishes on the answer subject, and subscribes to no
// wildcard there.

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nats-io/nats.go"
	sharedagentic "github.com/rysh-ai/rysh-cli-shared/agentic"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/gateway"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/teamapprove"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
	"github.com/rysh-ai/rysh-cli-code/internal/worktree"
)

// teamApprovalsSweep is how often expired upstream requests are closed.
var teamApprovalsSweep = 30 * time.Second

// teamApprovalsCallTimeout bounds each POST to the server.
const teamApprovalsCallTimeout = 10 * time.Second

// paneShareIndex is which panes are shared upstream, and how, readable from
// any goroutine. The share registry keeps it. Only a pane shared on its own
// counts (T1-2): a tab or workspace share needs the opt-in.
type paneShareIndex struct {
	mu    sync.Mutex
	modes map[string]string
	ids   map[string]string // pane id -> share id (SHARED-PANES share route)
}

func newPaneShareIndex() *paneShareIndex {
	return &paneShareIndex{modes: map[string]string{}, ids: map[string]string{}}
}

func (ix *paneShareIndex) record(entityType, entityID, mode string) {
	if ix == nil || entityType != "pane" {
		return
	}
	ix.mu.Lock()
	ix.modes[entityID] = mode
	ix.mu.Unlock()
}

func (ix *paneShareIndex) forget(entityID string) {
	if ix == nil {
		return
	}
	ix.mu.Lock()
	delete(ix.modes, entityID)
	delete(ix.ids, entityID)
	ix.mu.Unlock()
}

// setShareID records the share id of a pane's own share.
func (ix *paneShareIndex) setShareID(entityType, entityID, shareID string) {
	if ix == nil || entityType != "pane" {
		return
	}
	ix.mu.Lock()
	ix.ids[entityID] = shareID
	ix.mu.Unlock()
}

// shareID is the id of paneID's own control share, "" otherwise.
func (ix *paneShareIndex) shareID(paneID string) string {
	if ix == nil {
		return ""
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.modes[paneID] != "control" {
		return ""
	}
	return ix.ids[paneID]
}

func (ix *paneShareIndex) share(paneID string) teamapprove.Share {
	if ix == nil {
		return teamapprove.ShareNone
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	switch ix.modes[paneID] {
	case "control":
		return teamapprove.ShareControl
	case "view":
		return teamapprove.ShareView
	}
	return teamapprove.ShareNone
}

// teamApprovalsRunner holds the subscriptions that feed one Bridge.
type teamApprovalsRunner struct {
	subs     []*nats.Subscription
	stopOnce sync.Once
	done     chan struct{}
}

// paneFromApprovalSubject is <id> in {session}.pane.<id>.approval.<verb>.
func paneFromApprovalSubject(subject string) string {
	t := strings.Split(subject, ".")
	if len(t) < 4 {
		return ""
	}
	return t[len(t)-3]
}

func teamApprovalsDecode(data []byte, tag string, into any) bool {
	var env msg.NATSEnvelope
	if json.Unmarshal(data, &env) != nil || env.TypeTag != tag {
		return false
	}
	return json.Unmarshal(env.Payload, into) == nil
}

// startTeamApprovalsRunner subscribes the bridge to the local bus and to its
// own answer subject on up. It refuses unless that subject is one literal
// subject (a minted daemon id, a single-token workspace).
func startTeamApprovalsRunner(local *nats.Conn, pub *msg.NATSPublisher, up *nats.Conn, workspace string, b *teamapprove.Bridge) (*teamApprovalsRunner, error) {
	answerSubject, ok := teamapprove.AnswerSubject(workspace, b.DaemonID)
	if !ok {
		return nil, errors.New("team approvals: no literal answer subject for this daemon")
	}
	b.Respond = func(paneID string, resp msg.MsgApprovalResponse) {
		_ = pub.Send(msg.T("pane", paneID, "approval", "response"), &resp)
	}
	if b.Notice == nil {
		b.Notice = func(paneID, line string) { _ = pub.SendConversation(paneID, teamApprovalsNotice(line)) }
	}
	if b.Log == nil {
		b.Log = func(m string, kv ...any) { slog.Info(m, kv...) }
	}
	r := &teamApprovalsRunner{done: make(chan struct{})}
	ctx := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), teamApprovalsCallTimeout)
	}
	add := func(s *nats.Subscription, err error) error {
		if err != nil {
			r.Stop()
			return err
		}
		r.subs = append(r.subs, s)
		return nil
	}
	if err := add(local.Subscribe(msg.T("pane", "*", "approval", "request"), func(m *nats.Msg) {
		var req msg.MsgApprovalRequest
		if !teamApprovalsDecode(m.Data, msg.TagApprovalRequest, &req) {
			return
		}
		c, cancel := ctx()
		defer cancel()
		b.Request(c, paneFromApprovalSubject(m.Subject), req)
	})); err != nil {
		return nil, err
	}
	if err := add(local.Subscribe(msg.T("pane", "*", "approval", "response"), func(m *nats.Msg) {
		var resp msg.MsgApprovalResponse
		if !teamApprovalsDecode(m.Data, msg.TagApprovalResponse, &resp) {
			return
		}
		c, cancel := ctx()
		defer cancel()
		b.Local(c, resp)
	})); err != nil {
		return nil, err
	}
	if err := add(up.Subscribe(answerSubject, func(m *nats.Msg) { b.Remote(m.Data) })); err != nil {
		return nil, err
	}
	_ = local.Flush()
	_ = up.Flush()
	go func() {
		t := time.NewTicker(teamApprovalsSweep)
		defer t.Stop()
		for {
			select {
			case <-r.done:
				return
			case <-t.C:
				c, cancel := ctx()
				b.Sweep(c)
				cancel()
			}
		}
	}()
	return r, nil
}

// Stop drops every subscription; nothing more is read or sent.
func (r *teamApprovalsRunner) Stop() {
	if r == nil {
		return
	}
	r.stopOnce.Do(func() {
		for _, s := range r.subs {
			_ = s.Unsubscribe()
		}
		close(r.done)
	})
}

// startTeamApprovals brings T1b up for this workspace: upstream on, a limits
// checker (the Team read), and a server-minted daemon id. The id and the
// upstream dial happen off the mailbox; the policy reads only immutable
// captures and mutex-guarded objects, never actor state.
func (w *WorkspaceActor) startTeamApprovals() {
	if w.teamApprovals != nil || !w.cfg.Upstream.Enabled || w.limitChecker == nil || w.nc == nil || w.pub == nil {
		return
	}
	up := w.cfg.Upstream
	untrustedAtStart := w.cfg.WorkspaceUntrusted
	enforced := w.cfg.WorkspaceTrustEnforced
	ryshDir, configFile := w.cfg.RyshDir, w.cfg.ConfigFile
	onDisk := policyOnDiskFor(w.cfg.RyshDir, w.cfg.Policy.OrgFile, &w.centralPolicySeen)
	base := w.baseDir()
	checker := w.limitChecker
	shares := w.paneShares
	optIn := up.TeamApprovals
	together := up.ApprovalsTogether
	push := w.cfg.NotifyNeedsYou.Push == "rysh"
	remoteApprove := w.cfg.NotifyNeedsYou.ApprovePhone
	session := w.currentSessionName()
	fallback := w.ledgerDaemonID()
	local, pub := w.nc, w.pub
	var known func() []string
	if w.agSetup != nil {
		known = w.agSetup.KnownSecrets
	}
	self, system := w.selfPID, w.actorSystem
	if self == nil || system == nil {
		return
	}

	go func() {
		id, minted := gateway.DaemonIDMinted(context.Background(), up, ryshDir, session, fallback)
		if !minted {
			slog.Info("team approvals: no server-minted daemon id; approvals stay local at the pane")
			return
		}
		root := ""
		if worktree.IsGitRepo(base) {
			if r, err := worktree.RepoRoot(base); err == nil {
				root = r
			}
		}
		conn, err := dialUpstream(up, "rysh-team-approvals-"+session)
		if err != nil {
			slog.Info("team approvals: no upstream connection; approvals stay local at the pane", "err", err)
			return
		}
		b := &teamapprove.Bridge{
			API:      teamapprove.Client{URL: up.URL, APIKey: up.APIKey, WorkspaceID: up.Workspace},
			DaemonID: id,
			Policy: func(paneID string) teamapprove.Policy {
				return teamapprove.Policy{
					Trusted: teamApprovalsTrusted(untrustedAtStart, enforced, ryshDir, configFile),
					Team:    checker.CachedLimits().Team(),
					OptIn:   optIn,
					Share:   shares.share(paneID),
					// SC-C5b A1: the user's own held calls to their phone.
					Push:          push,
					RemoteApprove: remoteApprove,
					// SHARED-PANES TG-1/TG-2: the second person on a control share.
					Together: together,
					ShareID:  shares.shareID(paneID),
				}
			},
			// A1 S-2: the bridge is the only caller of Deliver.
			Deliver: sharedagentic.RemoteApprovals.Deliver,
			// A3: the app's share header line, display only.
			Held: teamApprovalsHeld(pub),
			PaneName: func(paneID string) string {
				res, err := system.Root.RequestFuture(self, &teamApprovalsPaneNameReq{paneID: paneID}, 2*time.Second).Result()
				if name, ok := res.(string); ok && err == nil {
					return name
				}
				return paneID
			},
			Redact: func(s string) string {
				var k []string
				if known != nil {
					k = known()
				}
				return tools.RedactSecrets(s, k)
			},
			Route: teamApprovalsRouteFor(root, onDisk),
		}
		r, err := startTeamApprovalsRunner(local, pub, conn, up.WorkspaceName(), b)
		if err != nil {
			conn.Close()
			slog.Info("team approvals: not started; approvals stay local at the pane", "err", err)
			return
		}
		teamapprove.SetActive(b) // PWA: the needs-you notifier reads open approvals
		system.Root.Send(self, &teamApprovalsStartedMsg{runner: r, conn: conn})
	}()
}

// teamApprovalsStartedMsg hands the started runner to the mailbox, which
// owns it from then on (and stops it with the workspace).
type teamApprovalsStartedMsg struct {
	runner *teamApprovalsRunner
	conn   *nats.Conn
}

func (w *WorkspaceActor) adoptTeamApprovals(m *teamApprovalsStartedMsg) {
	if w.teamApprovals != nil || w.shuttingDown {
		m.runner.Stop()
		m.conn.Close()
		return
	}
	w.teamApprovals, w.teamApprovalsConn = m.runner, m.conn
}

func (w *WorkspaceActor) stopTeamApprovals() {
	if w.teamApprovals != nil {
		teamapprove.SetActive(nil)
	}
	w.teamApprovals.Stop()
	if w.teamApprovalsConn != nil {
		w.teamApprovalsConn.Close()
	}
	w.teamApprovals, w.teamApprovalsConn = nil, nil
}

// teamApprovalsTrusted is workspaceTrustNow from immutable captures: an
// untrusted start stays untrusted; an enforced one re-hashes the files, so a
// pull that edits the config stops sending at once.
func teamApprovalsTrusted(untrustedAtStart, enforced bool, ryshDir, configFile string) bool {
	if untrustedAtStart {
		return false
	}
	if !enforced {
		return true
	}
	ok, _ := config.WorkspaceTrust(ryshDir, configFile)
	return ok
}

// teamApprovalsNotice is the line an answer from rysh.ai leaves in the pane
// (SC-C5b C5-3).
func teamApprovalsNotice(line string) *msg.ConversationMessage {
	return &msg.ConversationMessage{
		TurnID:           msg.NewTurnID(),
		TurnType:         msg.TurnAnswer,
		ConversationType: msg.ConvAI,
		InputType:        msg.InputPrompt,
		MessageSource:    msg.SourceSystem,
		Content:          line + "\n",
		TimestampMs:      msg.NowMs(),
	}
}

// teamApprovalsPaneNameReq asks the mailbox for a pane's given name (the
// bridge runs on a NATS goroutine and never reads actor state).
type teamApprovalsPaneNameReq struct{ paneID string }

// teamApprovalsPaneName is the given name the record shows: at most 64
// bytes, cut on a rune boundary; the pane id when it has none.
func (w *WorkspaceActor) teamApprovalsPaneName(paneID string) string {
	name := ""
	if p := w.findPaneSnapshot(paneID); p != nil {
		name = p.GivenName
	}
	if name == "" {
		return paneID
	}
	for len(name) > 64 {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	return name
}
