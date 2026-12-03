// SPDX-License-Identifier: Apache-2.0

package mcpserve

// webhook.go — pane-state events POSTed to a URL the user names (`rysh mcp
// serve --http --webhook <url>`, T3-5). Each body is one Event as JSON, signed
// with the session's webhook secret (HMAC-SHA256 in X-Rysh-Signature) so the
// receiver can tell rysh's posts from anyone else's.
//
// The URL is https, or plain http only to this machine; a URL carrying a user
// or password is refused (it would put a credential on the command line).
// Redirects are not followed: a hook is delivered where the user said or not
// at all.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// SignatureHeader carries "sha256=<hex hmac of the body>".
const SignatureHeader = "X-Rysh-Signature"

// IsLoopbackHost reports whether host (no port) is this machine by name or
// literal address.
func IsLoopbackHost(host string) bool {
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ValidateWebhookURL says why raw may not be a webhook target, or nil.
func ValidateWebhookURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("webhook URL: %v", err)
	}
	if u.User != nil {
		return errors.New("webhook URL must not carry a user or password")
	}
	if u.Host == "" || u.Hostname() == "" {
		return fmt.Errorf("webhook URL %q has no host", raw)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if IsLoopbackHost(u.Hostname()) {
			return nil
		}
		return fmt.Errorf("webhook URL %q: plain http is only allowed to this machine (127.0.0.1, ::1, localhost); use https", raw)
	default:
		return fmt.Errorf("webhook URL %q: scheme must be https (or http to this machine)", raw)
	}
}

// Sign is the X-Rysh-Signature value for body.
func Sign(secret, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// Webhook delivers events to one URL.
type Webhook struct {
	URL    string
	Secret []byte
	// Client sends the posts; nil is a client with a 5 s timeout. Either way
	// redirects are not followed.
	Client *http.Client
	// Tries is how many attempts one event gets (default 3); Backoff is the
	// wait after the first failure, doubled after each next one (default 1 s).
	Tries   int
	Backoff time.Duration
}

var errRedirect = errors.New("webhook answered with a redirect; not followed")

func (w *Webhook) client() *http.Client {
	c := http.Client{Timeout: 5 * time.Second}
	if w.Client != nil {
		c = *w.Client
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return errRedirect }
	return &c
}

// Deliver posts ev, retrying a failed attempt; a 2xx answer is delivered.
func (w *Webhook) Deliver(ctx context.Context, ev Event) error {
	body, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	tries := w.Tries
	if tries <= 0 {
		tries = 3
	}
	wait := w.Backoff
	if wait <= 0 {
		wait = time.Second
	}
	c := w.client()
	var last error
	for i := 0; i < tries; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
			wait *= 2
		}
		last = w.post(ctx, c, body)
		if last == nil || errors.Is(last, errRedirect) {
			return last
		}
	}
	return last
}

func (w *Webhook) post(ctx context.Context, c *http.Client, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "rysh-mcp-webhook")
	req.Header.Set(SignatureHeader, Sign(w.Secret, body))
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("webhook answered %s", resp.Status)
	}
	return nil
}

// Forward delivers every event from evs to w, one at a time, until ctx ends
// or evs closes. A failed delivery is reported to onErr and dropped.
func (w *Webhook) Forward(ctx context.Context, evs <-chan Event, onErr func(error)) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-evs:
			if !ok {
				return
			}
			if err := w.Deliver(ctx, ev); err != nil && onErr != nil {
				onErr(err)
			}
		}
	}
}
