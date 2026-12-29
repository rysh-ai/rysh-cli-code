// SPDX-License-Identifier: Apache-2.0

package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// DeviceCode is what a computer shows while `##upstream login` waits for a
// signed-in phone (or the rysh.ai web) to approve it (PHONE-SIGNIN, E-142).
type DeviceCode struct {
	UserCode                string
	VerificationURI         string
	VerificationURIComplete string
	ExpiresIn               int // seconds
	Interval                int // seconds between polls
}

// DeviceLoginOpts configures DeviceLogin.
type DeviceLoginOpts struct {
	Base  string           // the server the computer polls; the key is used only against it
	Label string           // the computer's name, shown on the phone
	Show  func(DeviceCode) // prints the code and the QR
	// Sleep waits between polls; nil = a real, context-aware wait.
	Sleep func(ctx context.Context, d time.Duration) error
}

const (
	deviceDefaultInterval = 5 * time.Second
	deviceSlowDownStep    = 5 * time.Second // RFC 8628 s3.5
	deviceDefaultExpiry   = 10 * time.Minute
	deviceMaxExpiry       = 30 * time.Minute
	deviceMaxBody         = 64 << 10
)

// KeyClient is the HTTP client for every call that carries a key or a device
// code (T2 ledger 1805 DV-9, the activation C3 rule): no proxy from the
// environment, no redirect followed, a timeout.
func KeyClient() *http.Client {
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{Proxy: nil, TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 10 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// CheckKeyBase accepts the base a key may be sent to: https, or plain http to
// a loopback host only (a local server or a test). It returns the base with no
// trailing slash.
func CheckKeyBase(base string) (string, error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.User != nil {
		return "", fmt.Errorf("%q is not a server URL: use https://<host>", base)
	}
	switch u.Scheme {
	case "https":
		return base, nil
	case "http":
		h := u.Hostname()
		if ip := net.ParseIP(h); h == "localhost" || (ip != nil && ip.IsLoopback()) {
			return base, nil
		}
	}
	return "", fmt.Errorf("%s: a sign-in key is only sent over https (plain http only to this machine)", base)
}

// DeviceLogin runs the device flow against o.Base and returns the minted API
// key. The base it polled is the only server the key is meant for: whatever
// server_url or workspace_id the token answer carries is ignored (DV-4). No
// code or key is ever logged or put in an error (DV-8).
// DeviceGrant is what an approved sign-in hands back: the key, and on a
// product site whose approver named one of their companies, a one-time
// company connect code (corpex binding via login, sprint 0.2.36). The code is
// a credential: it is claimed once, never printed.
type DeviceGrant struct {
	APIKey             string
	CompanyConnectCode string
}

// DeviceLogin is DeviceLoginGrant for a caller that needs only the key.
func DeviceLogin(ctx context.Context, o DeviceLoginOpts) (string, error) {
	g, err := DeviceLoginGrant(ctx, o)
	return g.APIKey, err
}

// DeviceLoginGrant runs the device flow and returns the whole grant.
func DeviceLoginGrant(ctx context.Context, o DeviceLoginOpts) (DeviceGrant, error) {
	base, err := CheckKeyBase(o.Base)
	if err != nil {
		return DeviceGrant{}, err
	}
	if err := localonly.Check("upstream"); err != nil {
		return DeviceGrant{}, err
	}
	sleep := o.Sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	c := KeyClient()

	var code struct {
		DeviceCode              string `json:"device_code"`
		UserCode                string `json:"user_code"`
		VerificationURI         string `json:"verification_uri"`
		VerificationURIComplete string `json:"verification_uri_complete"`
		ExpiresIn               int    `json:"expires_in"`
		Interval                int    `json:"interval"`
	}
	status, body, err := postJSON(ctx, c, base+"/api/device/code", map[string]string{"label": o.Label})
	if err != nil {
		return DeviceGrant{}, err
	}
	if status != http.StatusOK || json.Unmarshal(body, &code) != nil || code.DeviceCode == "" || code.UserCode == "" {
		return DeviceGrant{}, fmt.Errorf("%s did not give a sign-in code (HTTP %d) — is that a rysh server?", base, status)
	}
	interval := time.Duration(code.Interval) * time.Second
	if interval <= 0 {
		interval = deviceDefaultInterval
	}
	expiry := time.Duration(code.ExpiresIn) * time.Second
	if expiry <= 0 || expiry > deviceMaxExpiry {
		expiry = deviceDefaultExpiry
	}
	if o.Show != nil {
		o.Show(DeviceCode{UserCode: code.UserCode, VerificationURI: code.VerificationURI,
			VerificationURIComplete: code.VerificationURIComplete, ExpiresIn: int(expiry / time.Second), Interval: int(interval / time.Second)})
	}

	// last is what the latest failed poll got. A poll that fails in passing
	// (no answer, HTTP 429 or 5xx) does not end the sign-in: a person may
	// still be approving it, so the next poll carries on until expires_in.
	last := ""
	expired := func() error {
		if last != "" {
			return fmt.Errorf("the sign-in code expired before it was approved; sign in again (the last poll got %s)", last)
		}
		return errors.New("the sign-in code expired before it was approved; sign in again")
	}
	for waited := time.Duration(0); ; {
		if waited >= expiry {
			return DeviceGrant{}, expired()
		}
		if err := sleep(ctx, interval); err != nil {
			return DeviceGrant{}, err
		}
		waited += interval
		status, body, err := postJSON(ctx, c, base+"/api/device/token", map[string]string{"device_code": code.DeviceCode})
		if err != nil {
			if ctx.Err() != nil {
				return DeviceGrant{}, ctx.Err()
			}
			last = "no answer from the server"
			continue
		}
		if status == http.StatusTooManyRequests || status >= 500 {
			last = fmt.Sprintf("HTTP %d", status)
			if status == http.StatusTooManyRequests {
				interval += deviceSlowDownStep
			}
			continue
		}
		if status == http.StatusOK {
			var tok struct {
				APIKey             string `json:"api_key"`
				CompanyConnectCode string `json:"company_connect_code"`
			}
			if json.Unmarshal(body, &tok) != nil || tok.APIKey == "" {
				return DeviceGrant{}, fmt.Errorf("%s approved the sign-in but sent no key", base)
			}
			return DeviceGrant{APIKey: tok.APIKey, CompanyConnectCode: strings.TrimSpace(tok.CompanyConnectCode)}, nil
		}
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &e)
		switch e.Error {
		case "authorization_pending":
		case "slow_down":
			interval += deviceSlowDownStep
		case "access_denied":
			return DeviceGrant{}, errors.New("the sign-in was denied")
		case "expired_token":
			return DeviceGrant{}, expired()
		default:
			return DeviceGrant{}, fmt.Errorf("%s answered the sign-in poll with HTTP %d", base, status)
		}
	}
}

// postJSON posts v as JSON with the key client and returns the status and a
// bounded body. Transport errors name only the base, never the body.
func postJSON(ctx context.Context, c *http.Client, endpoint string, v any) (int, []byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, ctx.Err()
		}
		return 0, nil, fmt.Errorf("could not reach %s — check the URL and your network", req.URL.Host)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, deviceMaxBody))
	return resp.StatusCode, body, nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
