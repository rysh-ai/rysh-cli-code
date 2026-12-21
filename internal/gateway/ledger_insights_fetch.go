// SPDX-License-Identifier: Apache-2.0

package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// ledger_insights_fetch.go — TEAM-INSIGHTS manager page (rysh-cli-app, sprint
// 0.2.30 row C): the page reads the local web server, which asks the workspace
// over the bus; the ledger makes the upstream call here with this daemon's
// key, so the key never leaves the daemon. The upstream decides who may read
// (admin only), and its status and JSON body go back unchanged.

// insightsMaxBody bounds the upstream answer (12 weeks for a large team).
const insightsMaxBody = 1 << 20

// ErrNoUpstream: governance is off or the upstream is not configured, so no
// call was made.
var ErrNoUpstream = errors.New("gateway: no upstream")

// insightsHTTPClient is the client for the manager page's read. It carries the
// key, so it follows no redirect (a 3xx comes back as the answer) and takes no
// proxy from the environment.
func insightsHTTPClient() *http.Client {
	// The insights read carries the daemon key: the same client as every
	// other key call (LEDGER-KEY-CLIENT: no proxy, no redirect, no plain
	// http off loopback).
	return keyHTTPClient()
}

// FetchInsights reads the upstream GET /api/workspaces/<ws>/insights?weeks=N
// (weeks 1..12) with this daemon's key. It returns the upstream status and
// JSON body; a body that is not JSON becomes {"error": ...} with the same
// status. A redirect, a body over insightsMaxBody or a failed call is an error.
func (c *LedgerClient) FetchInsights(ctx context.Context, weeks int) (int, []byte, error) {
	if err := localonly.Check("gateway"); err != nil || !c.Enabled() {
		return 0, nil, ErrNoUpstream
	}
	if weeks < 1 || weeks > 12 {
		return 0, nil, fmt.Errorf("gateway: weeks must be 1..12, not %d", weeks)
	}
	base, err := url.Parse(strings.TrimRight(c.cfg.URL, "/"))
	if err != nil || base.Host == "" || !insightsSchemeOK(base) {
		return 0, nil, errors.New("gateway: the upstream URL must be https (or a loopback http)")
	}
	u := *base
	u.Path = base.Path + "/api/workspaces/" + url.PathEscape(c.cfg.Workspace) + "/insights"
	u.RawPath, u.RawQuery, u.Fragment = "", "weeks="+strconv.Itoa(weeks), ""
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	c.authorize(req)
	resp, err := c.insightsDo(req)
	if err != nil {
		return 0, nil, fmt.Errorf("gateway: insights read failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return 0, nil, fmt.Errorf("gateway: the upstream answered %d (redirect not followed)", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, insightsMaxBody+1))
	if err != nil {
		return 0, nil, fmt.Errorf("gateway: insights read failed: %w", err)
	}
	if len(body) > insightsMaxBody {
		return 0, nil, errors.New("gateway: the insights answer is over 1 MiB")
	}
	if !json.Valid(body) {
		body, _ = json.Marshal(map[string]string{"error": "the server answered " + strconv.Itoa(resp.StatusCode) + " without JSON"})
	}
	return resp.StatusCode, body, nil
}

// insightsSchemeOK allows https, and plain http only to a loopback host (a
// server on this machine).
func insightsSchemeOK(u *url.URL) bool {
	switch u.Scheme {
	case "https":
		return true
	case "http":
		h := u.Hostname()
		if h == "localhost" {
			return true
		}
		ip := net.ParseIP(h)
		return ip != nil && ip.IsLoopback()
	}
	return false
}
