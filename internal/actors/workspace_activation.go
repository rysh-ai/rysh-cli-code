// SPDX-License-Identifier: Apache-2.0

package actors

// A1 (client half): when the first agent pane of a signed-in user starts, the
// daemon tells their rysh server so, once (internal/activation holds the
// request, the marker and the outcomes). Three gates sit here, on the actor,
// before anything leaves (cli-core's review, conditions C1-C3):
//
//   - C1: never from an untrusted workspace (WT-3/WT-6);
//   - C2: the server and the key are one PAIR from one source — the
//     RYSH_SERVER_URL variable with the RYSH_API_KEY secret, or upstream.url
//     with upstream.api_key — never one half of each;
//   - C3: https (or http to loopback) and no redirect: internal/activation.
//
// It is off with `[rysh] activation_report: false` or RYSH_NO_ACTIVATION=1.

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/activation"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/meeting"
)

// activationTimeout bounds the one request: a hung server costs one goroutine
// for this long, never the actor.
const activationTimeout = 10 * time.Second

// activationAgentStarted is the in-process notice that rysh's own agent took
// a turn in a pane. It never travels the bus, so nothing outside the daemon
// can raise it.
type activationAgentStarted struct{ paneID string }

// activationNotice is how a pane reaches its workspace with that notice: the
// workspace sets it when it starts. A pane has no workspace PID of its own,
// and the only pane-to-workspace subject (ws.inbox) is open to every bus
// client.
var activationNotice atomic.Pointer[func(paneID string)]

// noteAgentRun is the pane's side: rysh's own agent is about to run in paneID.
func noteAgentRun(paneID string) {
	if f := activationNotice.Load(); f != nil {
		(*f)(paneID)
	}
}

// setActivationNotice points noteAgentRun at this workspace.
func (w *WorkspaceActor) setActivationNotice() {
	sys, self := w.actorSystem, w.selfPID
	if sys == nil || self == nil {
		return
	}
	f := func(paneID string) { sys.Root.Send(self, &activationAgentStarted{paneID: paneID}) }
	activationNotice.Store(&f)
}

// activationConn resolves the server and key the report would use, as one
// pair (C2), or says why there is none. A RYSH_SERVER_URL that a file in the
// workspace set (the config or persist tier, which a cloned repo can carry)
// gets the key only when it is a rysh server or the one RYSH_UPSTREAM_URL
// names — the R3 / ledger-167 rule.
func (w *WorkspaceActor) activationConn(paneID string) (activation.Conn, string) {
	scopes := w.secretScopeChain(paneID)
	if u, src, ok := w.activationServerVar(scopes); ok {
		if (src == secretSourceConfig || src == secretSourcePersist) && !config.EnvSecretMayGoTo(u) {
			return activation.Conn{}, MeetingServerVar + " comes from a file in the workspace and names a server that is not a rysh server"
		}
		var key string
		if w.secrets != nil {
			key, _, _, _ = w.secrets.GetLayered(scopes, meeting.RyshAPIKeySecret)
		}
		if key == "" {
			return activation.Conn{}, MeetingServerVar + " is set and " + meeting.RyshAPIKeySecret + " is not"
		}
		return activation.Conn{URL: u, Key: key}, ""
	}
	up := w.cfg.Upstream
	if !up.Enabled || up.URL == "" || up.APIKey == "" {
		return activation.Conn{}, "not signed in"
	}
	return activation.Conn{URL: up.URL, Key: up.APIKey}, ""
}

// activationServerVar is resolveNamedLayered for RYSH_SERVER_URL, with the
// tier the value came from.
func (w *WorkspaceActor) activationServerVar(scopes []string) (string, secretSource, bool) {
	for _, s := range []*namedStore{w.secrets, w.variables} {
		if s == nil {
			continue
		}
		if v, src, _, ok := s.getLayeredScoped(scopes, MeetingServerVar); ok && trimSecret(v) != "" {
			return trimSecret(v), src, true
		}
	}
	if v := trimSecret(os.Getenv(MeetingServerVar)); v != "" {
		return v, secretSourceEnv, true
	}
	return "", "", false
}

// noteAgentStarted runs on the actor whenever the daemon starts an agent in a
// pane. It returns why nothing is sent, or "" when a report went off — at
// most one try per server per daemon process; the marker file makes it once
// per user for good. A pane an onboarding template opened (markTemplatePane)
// also sends that template's word, once, at this same point (ONBOARD-2 C3).
func (w *WorkspaceActor) noteAgentStarted(paneID string) string {
	name := w.templatePanes[paneID]
	delete(w.templatePanes, paneID)
	why := w.noteActivation(paneID, "")
	if name != "" {
		w.noteActivation(paneID, name)
	}
	return why
}

// noteActivation sends agent_pane (template "") or template's word, under
// every A1 rule; it returns why nothing is sent.
func (w *WorkspaceActor) noteActivation(paneID, template string) string {
	if !w.cfg.ActivationReport {
		return "activation_report is off"
	}
	if untrusted, _ := w.workspaceTrustNow(); untrusted {
		return "the workspace is untrusted"
	}
	conn, why := w.activationConn(paneID)
	if why != "" {
		return why
	}
	origin, err := activation.Origin(conn.URL)
	if err != nil {
		return "the server URL does not parse"
	}
	tried := origin
	if template != "" {
		tried = origin + " template:" + template
	}
	if w.activationTried[tried] {
		return "already tried in this process"
	}
	rep := w.activationReporter
	if rep == nil {
		path, err := activation.DefaultStatePath()
		if err != nil {
			return "no place for the marker: " + err.Error()
		}
		rep = &activation.Reporter{StatePath: path, HTTP: &http.Client{Timeout: activationTimeout}, UserAgent: "rysh-daemon"}
	}
	if w.activationTried == nil {
		w.activationTried = map[string]bool{}
	}
	w.activationTried[tried] = true
	w.activationWG.Add(1)
	go func() {
		defer w.activationWG.Done()
		ctx, cancel := context.WithTimeout(context.Background(), activationTimeout)
		defer cancel()
		report := func() (activation.Outcome, error) { return rep.ReportAgentPane(ctx, conn) }
		if template != "" {
			report = func() (activation.Outcome, error) { return rep.ReportTemplate(ctx, conn, template) }
		}
		out, err := report()
		switch out {
		case activation.Recorded:
			slog.Info("activation: reported", "server", origin, "template", template)
		case activation.Refused, activation.BadURL:
			// Once: this server is not tried again until the daemon restarts.
			slog.Warn("activation: the server refused the report", "server", origin, "outcome", out.String(), "err", err)
		default:
			slog.Debug("activation: not reported", "server", origin, "outcome", out.String(), "err", err)
		}
	}()
	return ""
}
