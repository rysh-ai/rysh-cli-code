// SPDX-License-Identifier: Apache-2.0

// Package localonly is SC-E9's local-only mode: one switch that every path
// talking to a rysh server (rysh-server, rysh.ai, packages.rysh.ai) asks
// before it connects. Model calls to the provider the user chose, and the
// integrations the user configures (chat platforms, trackers, MCP servers),
// are not rysh's servers and are not affected.
package localonly

import (
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
)

// EnvVar turns local-only mode on for one process ("1", "true", "yes", "on").
const EnvVar = "RYSH_LOCAL_ONLY"

var set atomic.Bool

// Set turns local-only mode on from the config (`[rysh] local_only: true`).
func Set(on bool) { set.Store(on) }

// Enabled reports whether local-only mode is on.
func Enabled() bool {
	if set.Load() {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv(EnvVar))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// Check refuses a connection to a rysh server while local-only mode is on.
// path names it, as in Paths.
func Check(path string) error {
	if !Enabled() {
		return nil
	}
	return fmt.Errorf("local-only mode is on: %s talks to a rysh server, so it is not used (turn off `[rysh] local_only` / %s to use it)", path, EnvVar)
}

// FirstPartyHosts are rysh's own gateways (config's first-party upstreams, the
// desktop app's TRUSTED_CONNECT_HOSTS). A model-provider endpoint on one of
// them, or a subdomain, is rysh's server (security-lead ledger 434 E9-3).
var FirstPartyHosts = []string{"rysh.ai", "letchat.ai"}

// endpointHost reads raw's host, lower-cased and without a trailing dot. A
// scheme-less endpoint ("rysh.ai/v1", "rysh.ai:443") is read as https. ok is
// false when no host can be read.
func endpointHost(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	h := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	return h, h != ""
}

// IsFirstParty reports whether raw's host is a first-party gateway.
func IsFirstParty(raw string) bool {
	h, ok := endpointHost(raw)
	if !ok {
		return false
	}
	for _, fp := range FirstPartyHosts {
		if h == fp || strings.HasSuffix(h, "."+fp) {
			return true
		}
	}
	return false
}

// CheckURL refuses an endpoint on a first-party gateway while local-only mode
// is on; any other endpoint (a model vendor, a local server) is not rysh's.
// It fails CLOSED (ledger 434 E9-6): an endpoint whose host cannot be read is
// refused too. An empty endpoint is none (a provider without one).
func CheckURL(path, raw string) error {
	if !Enabled() || strings.TrimSpace(raw) == "" {
		return nil
	}
	if _, ok := endpointHost(raw); !ok {
		return Check(path + " endpoint " + raw + " (its host cannot be read)")
	}
	if !IsFirstParty(raw) {
		return nil
	}
	return Check(path + " endpoint " + raw)
}

// Path is one way rysh itself talks to a rysh server.
type Path struct {
	Name string
	What string
}

// Paths is every rysh-server path, for `rysh privacy` and the tests.
var Paths = []Path{
	{"activation", "one usage report to the rysh server you are signed in to (first agent pane)"},
	{"upstream", "sharing, sync and the server control plane, when [upstream] is configured"},
	{"gateway", "governance totals of model use (never prompts or replies), when upstream governance is on"},
	{"limits", "plan limit checks against your rysh server"},
	{"team-approvals", "team approvals through your rysh server"},
	{"peer", "peer board messages through a server workspace"},
	{"registry", "the package index at packages.rysh.ai (rysh install)"},
	{"phone-push", "needs-you alerts to your phone through rysh.ai"},
	{"sandboxes", "features that run on rysh.ai's own machines (not generally available)"},
	{"company", "the AI-native company you connected (ry connect)"},
	{"family", "heymates family features on your rysh server"},
	{"meeting", "meeting rooms on rysh's LiveKit server (rysh meeting host --server)"},
	{"chatbot", "chatbot sessions on the rysh server (the chatbot channel)"},
	{"model provider", "a model endpoint on rysh.ai or letchat.ai (a vendor endpoint is not affected)"},
	{"crash-reports", "crash reports you choose to send from the desktop app (function names only; off unless you turn it on)"},
}
