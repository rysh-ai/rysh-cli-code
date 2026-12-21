// SPDX-License-Identifier: Apache-2.0

package needsyou

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"time"
)

// Alert is what a sink is told. Every field is a name, an id, a reason word or
// a time: nothing from a pane's screen.
type Alert struct {
	// Event is EventNeedsYou (also when empty), EventDone, EventDigest, EventHealth or EventSpend.
	Event    string
	Session  string
	Host     string
	PaneID   string
	PaneName string
	Reason   string
	Since    int64 // unix millis
	// Ran is how long a finished run took (EventDone only).
	Ran time.Duration
	// Date is the daily report's local date (EventDigest only).
	Date string
	// Level and Scope (EventSpend only): the percentage reached, and of which
	// ceiling (msg.UsageScopePane, UsageScopePaneUSD or UsageScopeTenant).
	Level int
	Scope string
	// Tenant is the customer of a tenant-scope spend alert.
	Tenant string
}

// eventTaker is a sink that sends only some events; a sink without it sends
// every event.
type eventTaker interface {
	Takes(event string) bool
}

// event is a.Event, with the needs-you default.
func (a Alert) event() string {
	if a.Event == "" {
		return EventNeedsYou
	}
	return a.Event
}

// forSinks is a as a sink sends it: a digest names no pane and no reason.
func (a Alert) forSinks() Alert {
	if a.event() == EventDigest {
		a.PaneID, a.PaneName, a.Reason = "", "", ""
	}
	return a
}

// Text is the one-line, human form of the alert (a push notification's body).
func (a Alert) Text() string {
	var s string
	switch a.event() {
	case EventHealth:
		switch a.Reason {
		case HealthIdle:
			s = "rysh: " + a.PaneName + " is idle"
		case HealthLoop:
			s = "rysh: " + a.PaneName + " looks stuck (repeating a tool call)"
		default:
			s = "rysh: " + a.PaneName + " looks stuck (no output)"
		}
	case EventDigest:
		s = "rysh: daily report " + a.Date + " is ready"
	case EventSpend:
		s = a.spendText()
	case EventDone:
		verb := "finished"
		if a.Reason == ReasonFailed {
			verb = "failed"
		}
		s = "rysh: " + a.PaneName + " " + verb + " after " + a.Ran.Round(time.Second).String()
	default:
		s = "rysh: " + a.PaneName + " needs you"
		if a.Reason != "" {
			s += " (" + a.Reason + ")"
		}
	}
	s += " — session " + a.Session
	if a.Host != "" {
		s += " on " + a.Host
	}
	return s
}

// Sink delivers an alert somewhere outside the session.
type Sink interface {
	Name() string
	Send(ctx context.Context, a Alert) error
}

// webhookTimeout bounds one POST.
const webhookTimeout = 10 * time.Second

// WebhookSink POSTs a fixed JSON document to a URL. The URL often carries a
// secret (an ntfy topic, a chat webhook token), so it is never put in an error
// or a log line.
type WebhookSink struct {
	url    string
	client *http.Client
}

// NewWebhookSink returns a sink for url. Redirects are not followed: the
// document goes where it was configured to go, or nowhere.
func NewWebhookSink(url string) *WebhookSink {
	return &WebhookSink{url: url, client: &http.Client{
		Timeout: webhookTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// Name implements Sink.
func (s *WebhookSink) Name() string { return "webhook" }

// webhookDoc is the wire document. Add fields, never rename.
type webhookDoc struct {
	Event    string `json:"event"`
	Session  string `json:"session"`
	Host     string `json:"host"`
	Pane     string `json:"pane"`
	PaneName string `json:"pane_name"`
	Reason   string `json:"reason"`
	Since    int64  `json:"since"`
	Text     string `json:"text"`
	// RanSeconds is set on a "done" event only.
	RanSeconds int64 `json:"ran_seconds,omitempty"`
	// Level, Scope and Tenant are set on a "spend" event only.
	Level  int    `json:"level,omitempty"`
	Scope  string `json:"scope,omitempty"`
	Tenant string `json:"tenant,omitempty"`
}

// Send implements Sink.
func (s *WebhookSink) Send(ctx context.Context, a Alert) error {
	a = a.forSinks()
	body, err := json.Marshal(webhookDoc{
		Event: a.event(), Session: a.Session, Host: a.Host, Pane: a.PaneID,
		PaneName: a.PaneName, Reason: a.Reason, Since: a.Since, Text: a.Text(),
		RanSeconds: int64(a.Ran / time.Second),
		Level:      a.Level, Scope: a.Scope, Tenant: a.Tenant,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, bytes.NewReader(body))
	if err != nil {
		return errors.New("webhook: invalid URL") // the parse error would quote it
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return errors.New("webhook: request failed") // *url.Error quotes the URL
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("webhook: HTTP %d", resp.StatusCode)
	}
	return nil
}

// CommandSink runs a program, without a shell, with the alert in RYSH_NOTIFY_*
// environment variables. It runs with the daemon's own environment and user,
// the same trust as every other command rysh.config.yaml configures.
type CommandSink struct{ argv []string }

// NewCommandSink returns a sink for argv (argv[0] is the program).
func NewCommandSink(argv []string) *CommandSink {
	return &CommandSink{argv: append([]string(nil), argv...)}
}

// Name implements Sink.
func (s *CommandSink) Name() string { return "command" }

// Send implements Sink. Output is discarded; a non-zero exit is an error.
func (s *CommandSink) Send(ctx context.Context, a Alert) error {
	if len(s.argv) == 0 {
		return errors.New("command: empty")
	}
	a = a.forSinks()
	cmd := exec.CommandContext(ctx, s.argv[0], s.argv[1:]...)
	cmd.Env = append(os.Environ(),
		"RYSH_NOTIFY_EVENT="+a.event(),
		"RYSH_NOTIFY_SESSION="+a.Session,
		"RYSH_NOTIFY_HOST="+a.Host,
		"RYSH_NOTIFY_PANE="+a.PaneID,
		"RYSH_NOTIFY_PANE_NAME="+a.PaneName,
		"RYSH_NOTIFY_REASON="+a.Reason,
		"RYSH_NOTIFY_SINCE="+strconv.FormatInt(a.Since, 10),
		"RYSH_NOTIFY_TEXT="+a.Text(),
		"RYSH_NOTIFY_RAN_SECONDS="+strconv.FormatInt(int64(a.Ran/time.Second), 10),
		"RYSH_NOTIFY_LEVEL="+strconv.Itoa(a.Level),
		"RYSH_NOTIFY_SCOPE="+a.Scope,
		"RYSH_NOTIFY_TENANT="+a.Tenant,
	)
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("command: %w", err)
	}
	return nil
}
