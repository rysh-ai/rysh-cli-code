// SPDX-License-Identifier: Apache-2.0

package needsyou

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// SessionClient is the part of cli.Client the runner uses (the same shape as
// remoteserve.SessionClient).
type SessionClient interface {
	RequestFromSubject(subject string, m interface{}, timeout time.Duration) (interface{}, error)
	// SubscribeExact subscribes to one exact subject (never a wildcard).
	SubscribeExact(subject string, fn func(interface{})) (unsubscribe func(), err error)
}

// Options configure Run.
type Options struct {
	Session  string
	Host     string // this machine's name, so a phone can tell hosts apart
	After    time.Duration
	Cooldown time.Duration
	// DoneAfter turns on "task done" alerts for runs at least this long
	// (0 = off). They share Cooldown and the sinks.
	DoneAfter time.Duration
	// Spend turns on spend alerts: the ledger's MsgUsageSpendAlert on its exact
	// subject goes to the sinks, once per crossing (no cooldown).
	Spend bool
	// SpendLevels are the configured levels (notify.spend): an alert at any
	// other level did not come from the ledger and is dropped.
	SpendLevels []int
	Sinks       []Sink
	// Health is the AGENT-HEALTH alarm (zero = off). Its Cooldown defaults
	// to Cooldown.
	Health HealthConfig
	// Nudge sends a restart nudge to a pane (nil = never). Run calls it only
	// for a stuck or looping raise that RestartPlan allows at that moment.
	Nudge func(paneID string, n Nudge) error
	// DailyMarker is the daily report's .last-daily marker (MORNING-REPORT):
	// when it names a new date, the sinks are told the report is ready.
	// "" = off.
	DailyMarker string
	// Rules are the per-pane notify.rules (rules.go), with quiet hours read
	// in Location (nil = the local zone).
	Rules    []Rule
	Location *time.Location
	// Tick is how often a pending raise is looked at again (default 2s).
	Tick   time.Duration
	Logger *slog.Logger
}

const (
	defaultTick     = 2 * time.Second
	snapshotTimeout = 5 * time.Second
	// sendTimeout bounds one alert on one sink.
	sendTimeout = 30 * time.Second
	// idleLook is how often the layout is read when nothing is pending and
	// nothing changed: a safety net for a missed layoutDirty.
	idleLook = 30 * time.Second
	// doneLook is how often the layout is read while "done" alerts are on: a
	// foreground program starting or ending does not signal layoutDirty, so
	// a run is timed to within this much.
	doneLook = 5 * time.Second
)

// Run watches the session until ctx ends. It reads the layout when it changes
// (exact subject ws.layoutDirty), while a raise is pending (every Tick), and
// every idleLook regardless.
func Run(ctx context.Context, c SessionClient, o Options) error {
	if len(o.Sinks) == 0 {
		return errors.New("needs-you notifier: no sink configured")
	}
	if o.Tick <= 0 {
		o.Tick = defaultTick
	}
	log := o.Logger
	if log == nil {
		log = slog.Default()
	}
	dirty := make(chan struct{}, 1)
	unsub, err := c.SubscribeExact(msg.T("ws", "layoutDirty"), func(interface{}) {
		select {
		case dirty <- struct{}{}:
		default:
		}
	})
	if err != nil {
		return fmt.Errorf("needs-you notifier: subscribe layout: %w", err)
	}
	defer unsub()

	// Spend alerts (SPEND-ALERT) arrive on the bus's goroutine and are sent
	// from this loop, which knows the panes' names.
	spends := make(chan *msg.MsgUsageSpendAlert, 64)
	if o.Spend {
		unsubSpend, err := c.SubscribeExact(msg.UsageSpendAlertSubject(), func(m interface{}) {
			if a, ok := m.(*msg.MsgUsageSpendAlert); ok && a != nil {
				select {
				case spends <- a:
				default:
					log.Warn("needs-you notifier: spend alert dropped, too many at once", "pane", a.PaneID)
				}
			}
		})
		if err != nil {
			return fmt.Errorf("needs-you notifier: subscribe spend alerts: %w", err)
		}
		defer unsubSpend()
	}
	names := map[string]string{} // pane id → name, from the last layout

	w := NewWatcher(o.After, o.Cooldown).WithRules(o.Rules, o.Location)
	dw := NewDoneWatcher(o.DoneAfter, o.Cooldown).WithRules(o.Rules, o.Location)
	sf := newSpendFilter(o.Rules, o.Location)
	if o.Health.Cooldown <= 0 {
		o.Health.Cooldown = o.Cooldown
	}
	var hw *Health
	healthLook := time.Duration(0)
	if o.Health.On() {
		hw = NewHealth(o.Health)
		// A quiet pane changes no layout: look on the tick, often enough for
		// the shortest check (time, not output, makes it stuck or idle).
		healthLook = doneLook
		for _, d := range []time.Duration{o.Health.NoOutput, o.Health.Idle} {
			if d > 0 && d < healthLook {
				healthLook = d
			}
		}
	}
	tick := time.NewTicker(o.Tick)
	defer tick.Stop()
	lastLook := time.Time{}
	lastDigest := digestDate(o.DailyMarker) // a report written before this start was already told
	look := func() {
		lastLook = time.Now()
		if d := digestDate(o.DailyMarker); digestToSend(d, lastDigest, time.Now()) {
			lastDigest = d
			a := Alert{Event: EventDigest, Session: o.Session, Host: o.Host, Date: d, Since: lastLook.UnixMilli()}
			for _, s := range o.Sinks {
				go deliver(ctx, log, s, a)
			}
		}
		reply, err := c.RequestFromSubject(msg.T("ws", "snapshot"),
			&msg.MsgGetWorkspaceSnapshot{LayoutOnly: true, NoHistories: true}, snapshotTimeout)
		if err != nil {
			log.Debug("needs-you notifier: snapshot failed", "err", err)
			return
		}
		r, ok := reply.(*msg.MsgWorkspaceSnapshotReply)
		if !ok {
			return
		}
		names = PaneNames(r.Snapshot.Tabs)
		now := time.Now()
		var alerts []Alert
		for _, d := range dw.Observe(now, StatesFromTabs(r.Snapshot.Tabs)) {
			alerts = append(alerts, Alert{Event: EventDone, Session: o.Session, Host: o.Host, PaneID: d.ID, PaneName: d.Name,
				Reason: d.Reason, Since: now.UnixMilli(), Ran: d.Ran})
		}
		for _, p := range w.Observe(now, PanesFromTabs(r.Snapshot.Tabs)) {
			alerts = append(alerts, Alert{Session: o.Session, Host: o.Host, PaneID: p.ID, PaneName: p.Name, Reason: p.Reason, Since: p.Since})
		}
		if hw != nil {
			for _, h := range hw.Observe(now, HealthSamplesFromTabs(r.Snapshot.Tabs)) {
				alerts = append(alerts, Alert{Event: EventHealth, Session: o.Session, Host: o.Host, PaneID: h.ID, PaneName: h.Name,
					Reason: h.Reason, Since: now.UnixMilli()})
				// The policy is read again here, at send time; the nudge's text
				// is fixed, never anything from the pane.
				if plan, err := hw.RestartPlan(h); o.Nudge != nil && err == nil {
					go func(id string) {
						if err := o.Nudge(id, plan); err != nil {
							log.Warn("needs-you notifier: nudge not sent", "pane", id, "err", err)
							return
						}
						log.Info("needs-you notifier: nudged", "pane", id)
					}(h.ID)
				}
			}
		}
		for _, a := range alerts {
			for _, s := range o.Sinks {
				if t, ok := s.(eventTaker); ok && !t.Takes(a.event()) {
					continue
				}
				go deliver(ctx, log, s, a)
			}
		}
	}
	look()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-dirty:
			look()
		case sa := <-spends:
			now := time.Now()
			a, bad, ok := spendAlert(sa, names, o.SpendLevels, now)
			if !ok {
				log.Warn("needs-you notifier: spend alert dropped, not one the ledger sends", "field", bad)
				continue
			}
			a.Session, a.Host, a.Since = o.Session, o.Host, now.UnixMilli()
			for _, x := range sf.Offer(now, a) {
				for _, s := range o.Sinks {
					go deliver(ctx, log, s, x)
				}
			}
		case <-tick.C:
			for _, x := range sf.Due(time.Now()) {
				for _, s := range o.Sinks {
					go deliver(ctx, log, s, x)
				}
			}
			since := time.Since(lastLook)
			if w.Pending() || since >= idleLook || (o.DoneAfter > 0 && since >= min(doneLook, o.DoneAfter)) ||
				(hw != nil && since >= healthLook) ||
				(dw.rules.anyFires(TriggerTestsFailed) && since >= doneLook) {
				look()
			}
		}
	}
}

// digestDate is the date the daily report marker at path names, or "" (no
// path, no file, not a YYYY-MM-DD, a link, not a regular file, or over
// markerCap bytes). A pane can write the reports dir: the open never follows
// a link and never waits on a FIFO (security-lead-rysh-code row 15854 LOW-1).
func digestDate(path string) string {
	if path == "" {
		return ""
	}
	f, err := os.OpenFile(path, os.O_RDONLY|markerOpenFlags, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return "" // a FIFO or a device is no marker
	}
	b, err := io.ReadAll(io.LimitReader(f, markerCap+1))
	if err != nil || len(b) > markerCap {
		return ""
	}
	d := strings.TrimSpace(string(b))
	if t, err := time.Parse("2006-01-02", d); err != nil || t.Format("2006-01-02") != d {
		return ""
	}
	return d
}

// deliver sends one alert on one sink: one try, logged, never retried (a
// retry loop toward a broken endpoint is how a notifier becomes a flood).
func deliver(ctx context.Context, log *slog.Logger, s Sink, a Alert) {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	var d *Deliveries
	var err error
	if cs, ok := s.(countingSink); ok {
		d, err = cs.sendCounted(ctx, a)
	} else {
		err = s.Send(ctx, a)
	}
	if silent(err) {
		return
	}
	if err != nil {
		log.Warn("needs-you notifier: alert not delivered", "sink", s.Name(), "pane", a.PaneID, "err", err)
		return
	}
	attrs := []any{"sink", s.Name(), "event", a.event(), "pane", a.PaneID, "reason", a.Reason}
	if d != nil {
		attrs = append(attrs, "sent", d.Sent, "gone", d.Gone, "failed", d.Failed)
	}
	log.Info("needs-you notifier: alert sent", attrs...)
}

// countingSink is a sink whose server says how many devices took an alert.
type countingSink interface {
	sendCounted(ctx context.Context, a Alert) (*Deliveries, error)
}

// errQuiet is a sink that has stopped sending on purpose (said so once):
// nothing was posted, so nothing is logged.
var errQuiet = errors.New("sink is quiet")

// markerCap bounds the marker read: a longer file is no marker.
const markerCap = 64

// digestToSend reports whether a digest goes out for the marker date d, the
// last one sent being lastSent: only a date later than that, and only local
// today or yesterday, so a marker a pane rewrites cannot make a flood
// (security-lead-rysh-code row 15854 LOW-2).
func digestToSend(d, lastSent string, now time.Time) bool {
	if d == "" || d <= lastSent {
		return false
	}
	return d == now.Format("2006-01-02") || d == now.AddDate(0, 0, -1).Format("2006-01-02")
}
