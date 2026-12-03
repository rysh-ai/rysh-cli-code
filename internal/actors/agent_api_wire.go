// SPDX-License-Identifier: Apache-2.0

package actors

// agent_api_wire.go — SC-C3: brings the hosted agent API runner (agent_api.go)
// up and down with the workspace. Only with upstream.agent_api set to read or
// steer, an upstream block, a tool set from cmd/rysh and a server-minted
// daemon id; otherwise nothing is dialed and no subject is subscribed
// (cli-core ask 5). The id and the dial happen off the mailbox; the policy
// gate and pane lookups are read through it.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/gateway"
	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/teamapprove"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
)

// agentAPISubject is ws.<ws>.agent_api.<daemon_id>, or false unless both parts
// are one literal token (never a wildcard; the id server-minted).
func agentAPISubject(workspace, daemonID string) (string, bool) {
	if !replyWorkspace.MatchString(workspace) || !replyDaemonID.MatchString(daemonID) {
		return "", false
	}
	return "ws." + workspace + ".agent_api." + daemonID, true
}

// Seams for tests: the upstream dial and the daemon id.
var (
	agentAPIDial     = dialUpstream
	agentAPIDaemonID = gateway.DaemonIDMinted
)

const agentAPISweepEvery = 30 * time.Second

// agentAPIWire is the running runner and what it holds.
type agentAPIWire struct {
	runner *agentAPIRunner
	conn   *nats.Conn
	subs   []*nats.Subscription
	stop   chan struct{}
	once   sync.Once
}

func (a *agentAPIWire) Stop() {
	if a == nil {
		return
	}
	a.once.Do(func() {
		close(a.stop)
		for _, s := range a.subs {
			_ = s.Unsubscribe()
		}
		if a.conn != nil {
			a.conn.Close()
		}
	})
}

type agentAPIStartedMsg struct{ wire *agentAPIWire }

// agentAPIGateReq asks the mailbox for the loaded policy's verdict.
type agentAPIGateReq struct{ m *msg.MsgCLIMCPGate }

type agentAPIGateReply struct{ reason, rule string }

// agentAPIPaneReq asks the mailbox what a pane is now.
type agentAPIPaneReq struct{ ref string }

type agentAPIPaneReply struct {
	pane apiPaneState
	ok   bool
}

// agentAPIResultsClient posts answers with the daemon's upstream key.
type agentAPIResultsClient struct {
	URL, APIKey, WorkspaceID string
	HTTP                     *http.Client
}

func (c agentAPIResultsClient) post(ctx context.Context, requestID string, a agentAPIAnswer) error {
	// SC-E9: this post goes to the rysh server on its own request.
	if err := localonly.Check("upstream"); err != nil {
		return err
	}
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(c.URL), "/"))
	if err != nil || u.Host == "" {
		return errors.New("agent api: no upstream server")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && apiLoopback(u.Hostname())) {
		return errors.New("agent api: the upstream server is not https")
	}
	if c.WorkspaceID == "" || strings.ContainsAny(c.WorkspaceID, "/?#") || !replyDaemonID.MatchString(requestID) {
		return errors.New("agent api: bad workspace or request id")
	}
	body, _ := json.Marshal(a)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		u.String()+"/api/workspaces/"+url.PathEscape(c.WorkspaceID)+"/agent-api/results/"+requestID, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	h := c.HTTP
	if h == nil {
		h = &http.Client{Timeout: 10 * time.Second}
	}
	cp := *h
	cp.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := cp.Do(req)
	if err != nil {
		return errors.New("agent api: could not reach the server")
	}
	resp.Body.Close()
	return nil
}

func apiLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// startAgentAPI brings SC-C3 up when upstream.agent_api is read or steer.
func (w *WorkspaceActor) startAgentAPI() {
	level := config.AgentAPILevel(w.cfg.Upstream.AgentAPI)
	toolsFor := agentAPIToolsFactory()
	if w.agentAPI != nil || level == "" || !w.cfg.Upstream.Enabled || toolsFor == nil {
		return
	}
	up := w.cfg.Upstream
	ryshDir, session, fallback := w.cfg.RyshDir, w.currentSessionName(), w.ledgerDaemonID()
	auditPath := w.mcpAuditPath()
	var known func() []string
	if w.agSetup != nil {
		known = w.agSetup.KnownSecrets
	}
	self, system := w.selfPID, w.actorSystem
	if self == nil || system == nil {
		return
	}
	go func() {
		id, minted := agentAPIDaemonID(context.Background(), up, ryshDir, session, fallback)
		if !minted {
			slog.Info("agent api: no server-minted daemon id; the hosted agent API is off")
			return
		}
		subject, ok := agentAPISubject(up.WorkspaceName(), id)
		if !ok {
			slog.Info("agent api: no literal subject for this daemon; the hosted agent API is off")
			return
		}
		conn, err := agentAPIDial(up, "rysh-agent-api-"+session)
		if err != nil {
			slog.Info("agent api: no upstream connection; the hosted agent API is off", "err", err)
			return
		}
		results := agentAPIResultsClient{URL: up.URL, APIKey: up.APIKey, WorkspaceID: up.WorkspaceName()}
		approvals := teamapprove.Client{URL: up.URL, APIKey: up.APIKey, WorkspaceID: up.WorkspaceName()}
		ask := func(m any) any {
			res, err := system.Root.RequestFuture(self, m, 2*time.Second).Result()
			if err != nil {
				return nil
			}
			return res
		}
		r := newAgentAPIRunner(agentAPIDeps{
			Level: level, DaemonID: id, Tools: toolsFor,
			Post:          results.post,
			PostSelf:      approvals.PostSelf,
			CloseApproval: approvals.Close,
			GateCheck: func(m *msg.MsgCLIMCPGate) (string, string) {
				rep, ok := ask(&agentAPIGateReq{m: m}).(agentAPIGateReply)
				if !ok {
					return "the session did not answer its policy gate (fail-closed)", "policy.load"
				}
				return rep.reason, rep.rule
			},
			Audit: func(e MCPAuditEntry) error { return appendMCPAudit(auditPath, e) },
			Redact: func(s string) string {
				var k []string
				if known != nil {
					k = known()
				}
				return tools.RedactSecrets(s, k)
			},
			Pane: func(ref string) (apiPaneState, bool) {
				rep, ok := ask(&agentAPIPaneReq{ref: ref}).(agentAPIPaneReply)
				return rep.pane, ok && rep.ok
			},
		})
		wire := &agentAPIWire{runner: r, conn: conn, stop: make(chan struct{})}
		sub, err := conn.Subscribe(subject, func(m *nats.Msg) {
			var req agentAPIRequest
			if json.Unmarshal(m.Data, &req) != nil {
				return
			}
			go r.handle(context.Background(), req)
		})
		if err != nil {
			conn.Close()
			slog.Info("agent api: not started", "err", err)
			return
		}
		wire.subs = append(wire.subs, sub)
		if level == "steer" {
			if ans, ok := teamapprove.AnswerSubject(up.WorkspaceName(), id); ok {
				if s, err := conn.Subscribe(ans, func(m *nats.Msg) {
					var a teamapprove.Answer
					if json.Unmarshal(m.Data, &a) == nil {
						go r.answer(a)
					}
				}); err == nil {
					wire.subs = append(wire.subs, s)
				}
			}
		}
		_ = conn.Flush()
		go func() {
			t := time.NewTicker(agentAPISweepEvery)
			defer t.Stop()
			for {
				select {
				case <-wire.stop:
					return
				case <-t.C:
					r.sweep(context.Background())
				}
			}
		}()
		slog.Info("agent api: on", "level", level)
		system.Root.Send(self, &agentAPIStartedMsg{wire: wire})
	}()
}

func (w *WorkspaceActor) adoptAgentAPI(m *agentAPIStartedMsg) {
	if w.agentAPI != nil || w.shuttingDown {
		m.wire.Stop()
		return
	}
	w.agentAPI = m.wire
}

func (w *WorkspaceActor) stopAgentAPI() {
	w.agentAPI.Stop()
	w.agentAPI = nil
}

// agentAPIPane resolves a pane by id, title or given name across all tabs.
func (w *WorkspaceActor) agentAPIPane(ref string) agentAPIPaneReply {
	id := w.resolvePaneID(ref)
	if id == "" {
		return agentAPIPaneReply{}
	}
	tab := w.findPaneTab(id)
	if tab == nil {
		return agentAPIPaneReply{}
	}
	snap := w.queryTabSnapshot(tab.id)
	if snap == nil {
		return agentAPIPaneReply{}
	}
	for p := range domain.PanesInTab(snap) {
		if p.ID == id {
			return agentAPIPaneReply{pane: apiPaneState{ID: p.ID, Program: p.Program, PGID: p.ProgramPGID}, ok: true}
		}
	}
	return agentAPIPaneReply{}
}
