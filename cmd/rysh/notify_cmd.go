// SPDX-License-Identifier: Apache-2.0

package main

// gap02 (G6): the daemon-side "needs you" notifier (internal/needsyou) and
// `rysh notify test`.
//
// The notifier is what makes "start it on another machine, close the laptop"
// safe: a session with no UI attached tells you, through a webhook or a
// command you configured, when an agent in it is waiting on you. It runs in
// the daemon whenever `notify: needs_you:` names a sink, and does nothing
// otherwise.
//
//	rysh notify test   — send one synthetic alert through the configured sinks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/cli"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/gateway"
	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/needsyou"
	"github.com/rysh-ai/rysh-cli-code/internal/progname"
	"github.com/rysh-ai/rysh-cli-code/internal/session"
	"github.com/rysh-ai/rysh-cli-code/internal/teamapprove"
)

const notifyUsage = "usage: rysh notify test"

// buildNeedsYouSinks turns the config into sinks. The webhook's ${NAME}
// references are resolved through .rysh/secrets and the environment; an error
// names a missing reference, never the URL. session is the connection the
// assistant sink asks its humanoid through; it is needed only when
// notify.needs_you.assistant is set.
func buildNeedsYouSinks(cfg config.Config, ryshDir string, session needsyou.Requester) ([]needsyou.Sink, error) {
	n := cfg.NotifyNeedsYou
	var sinks []needsyou.Sink
	if w := strings.TrimSpace(n.Webhook); w != "" {
		expanded, missing := config.ExpandEnvRefs(w, func(name string) (string, bool) {
			return config.LookupSecretRef(ryshDir, name)
		})
		if len(missing) > 0 {
			return nil, fmt.Errorf("notify.needs_you.webhook: unresolved reference(s) %s (set them with ##secret or in the environment)",
				strings.Join(missing, ", "))
		}
		u, err := url.Parse(expanded)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, errors.New("notify.needs_you.webhook: not an http(s) URL")
		}
		sinks = append(sinks, needsyou.NewWebhookSink(expanded))
	}
	if len(n.Command) > 0 {
		sinks = append(sinks, needsyou.NewCommandSink(n.Command))
	}
	if n.Assistant != "" {
		if session == nil {
			return nil, errors.New("notify.needs_you.assistant: no connection to the session")
		}
		sinks = append(sinks, needsyou.NewAssistantSink(session, n.Assistant))
	}
	if n.Push == "rysh" {
		// W5: the browsers that turned notifications on in the web UI, through the rysh server named by
		// upstream (its workspace key; the same checks as the hosted runner: https, key, workspace id).
		conn := hosted.Conn{URL: cfg.Upstream.URL, APIKey: cfg.Upstream.APIKey, WorkspaceID: cfg.Upstream.Workspace}
		if err := conn.Validate(); err != nil {
			return nil, fmt.Errorf("notify.needs_you.push: %w", err)
		}
		store := needsyou.NewSubscriptionStore(needsyou.SubscriptionsPath(ryshDir))
		pc := needsyou.PushConn{URL: conn.URL, APIKey: conn.APIKey, WorkspaceID: conn.WorkspaceID}
		sinks = append(sinks, needsyou.NewPushSink(store, pc))
		// PWA C1: also the signed-in user's own phone through rysh.ai (S3),
		// as this daemon's server-minted id; a reply comes back through the
		// daemon's reply runner against the wait S3 opens.
		mctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		id, err := mintDaemonID(mctx, cfg.Upstream, ryshDir, cfg.SessionName)
		cancel()
		if err != nil {
			// Said once (notify test, and the daemon's first alert), never silently left out.
			sinks = append(sinks, needsyou.NewOffSink("account-push", "no daemon id: "+err.Error()))
		} else {
			ap := needsyou.NewAccountPushSink(pc, id, needsyou.DaemonWaits())
			ap.ApprovalFor = teamapprove.OpenApprovalFor
			sinks = append(sinks, ap)
		}
	}
	return sinks, nil
}

// nudgeKeyGap lets the agent's TUI take each key (the interrupt first) before
// the next arrives.
const nudgeKeyGap = 400 * time.Millisecond

// paneNudger types an AGENT-HEALTH nudge into a pane through its raw input:
// the same path a person's keys take, nothing more.
func paneNudger(c *cli.Client) func(string, needsyou.Nudge) error {
	return func(paneID string, n needsyou.Nudge) error {
		subject := msg.T("pane", paneID, "rawinput")
		for i, k := range needsyou.NudgeKeys(n) {
			if i > 0 {
				time.Sleep(nudgeKeyGap)
			}
			if err := c.SendToSubject(subject, &msg.MsgRawKeyInput{PaneID: paneID, Data: k}); err != nil {
				return err
			}
		}
		return nil
	}
}

// mintDaemonID is the PWA account push's daemon id (tests stub it).
var mintDaemonID = gateway.MintDaemonID

// notifyHost names this machine in an alert, so a phone can tell hosts apart.
func notifyHost() string {
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	return h
}

// startNeedsYouNotifier starts the notifier for a daemon, when configured. The
// returned stop is nil when nothing was started. A configuration problem is
// logged and never stops the daemon.
func startNeedsYouNotifier(cfg config.Config, sessionName string, natsPort int, logger *slog.Logger) (stop func()) {
	n := cfg.NotifyNeedsYou
	for _, p := range n.Problems {
		logger.Warn(progname.Rewrite("rysh: needs-you notifier config"), "problem", p)
	}
	daily := cfg.NotifyDailyReport
	for _, p := range daily.Problems {
		logger.Warn(progname.Rewrite("rysh: daily report config"), "problem", p)
	}
	if !n.Enabled() {
		if daily.Enabled() && daily.Send {
			logger.Warn(progname.Rewrite("rysh: notify.daily_report.send needs a notify.needs_you sink; the report is only written"))
		}
		return nil
	}
	dailyMarker := ""
	if daily.Enabled() && daily.Send && cfg.RyshDir != "" {
		dailyMarker = filepath.Join(cfg.RyshDir, "reports", ".last-daily")
	}
	c, err := cli.NewPersistentClient(natsPort, sessionName)
	if err != nil {
		logger.Warn(progname.Rewrite("rysh: needs-you notifier disabled"), "err", err)
		return nil
	}
	sinks, err := buildNeedsYouSinks(cfg, cfg.RyshDir, c)
	if err != nil {
		c.Close()
		logger.Warn(progname.Rewrite("rysh: needs-you notifier disabled"), "err", err)
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		err := needsyou.Run(ctx, subscribeExactClient{c}, needsyou.Options{
			Session: sessionName, Host: notifyHost(), After: n.After, Cooldown: n.Cooldown,
			DoneAfter: n.DoneAfter, Spend: len(cfg.NotifySpend) > 0, SpendLevels: cfg.NotifySpend, Sinks: sinks, DailyMarker: dailyMarker, Logger: logger,
			Health: needsyou.HealthConfig{NoOutput: n.AgentHealth.NoOutput, Idle: n.AgentHealth.Idle,
				Repeat: n.AgentHealth.Repeat, Restart: n.AgentHealth.Restart},
			Nudge: paneNudger(c),
			Rules: needsYouRules(n.Rules),
		})
		if err != nil && !errors.Is(err, context.Canceled) {
			logger.Warn(progname.Rewrite("rysh: needs-you notifier stopped"), "err", err)
		}
	}()
	names := make([]string, 0, len(sinks))
	for _, s := range sinks {
		names = append(names, s.Name())
	}
	logger.Info(progname.Rewrite("rysh: needs-you notifier on"), "sinks", strings.Join(names, ","),
		"after", n.After.String(), "cooldown", n.Cooldown.String(), "done_after", n.DoneAfter.String(), "rules", len(n.Rules))
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
		c.Close()
	}
}

// needsYouRules hands the parsed notify.rules to the notifier.
func needsYouRules(in []config.NotifyRule) []needsyou.Rule {
	out := make([]needsyou.Rule, 0, len(in))
	for _, r := range in {
		out = append(out, needsyou.Rule{Pane: r.Pane, BlockedAfter: r.BlockedAfter, On: r.On, Quiet: r.Quiet, HoldApprovals: r.HoldApprovals,
			CostOverLevel: r.CostOverLevel})
	}
	return out
}

// notifyAssistantRequester connects `rysh notify test` to the running session,
// whose humanoid the assistant sink asks. A variable so tests can stand in.
var notifyAssistantRequester = func(cfg config.Config) (needsyou.Requester, func(), error) {
	store, err := session.NewStore(cfg)
	if err != nil {
		return nil, nil, err
	}
	c, err := cli.Connect(store, cfg.SessionName)
	if err != nil {
		return nil, nil, err
	}
	return c, c.Close, nil
}

// runNotifyCmd implements `rysh notify test`: one synthetic alert through each
// configured sink, so the path to your phone is proven before you leave.
func runNotifyCmd(cfg config.Config, args []string, out io.Writer) error {
	if len(args) != 2 || args[1] != "test" {
		return errors.New(progname.Rewrite(notifyUsage))
	}
	for _, p := range cfg.NotifyNeedsYou.Problems {
		fmt.Fprintln(out, "warning:", p)
	}
	if !cfg.NotifyNeedsYou.Enabled() {
		return errors.New("notify: no sink configured (set notify.needs_you.webhook, .command or .assistant in rysh.config.yaml)")
	}
	sess := cfg.SessionName
	if sess == "" {
		sess = "default"
	}
	var session needsyou.Requester
	if cfg.NotifyNeedsYou.Assistant != "" {
		c, closeSession, err := notifyAssistantRequester(cfg)
		if err != nil {
			return fmt.Errorf("notify.needs_you.assistant: the session is not reachable (start it first): %w", err)
		}
		defer closeSession()
		session = c
	}
	sinks, err := buildNeedsYouSinks(cfg, cfg.RyshDir, session)
	if err != nil {
		return err
	}
	a := needsyou.Alert{Session: sess, Host: notifyHost(), PaneID: "test", PaneName: "test", Reason: "test",
		Since: time.Now().UnixMilli()}
	failed := 0
	for _, s := range sinks {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		line, ok := needsyou.Probe(ctx, s, a)
		cancel()
		if !ok {
			failed++
		}
		fmt.Fprintf(out, "%s: %s\n", s.Name(), line)
	}
	if failed > 0 {
		return fmt.Errorf("notify: %d of %d sink(s) failed", failed, len(sinks))
	}
	return nil
}
