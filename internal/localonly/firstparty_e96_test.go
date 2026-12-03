// SPDX-License-Identifier: Apache-2.0

package localonly

import "testing"

// E9-6 (security-lead ledger 434): the check must not fail open. A scheme-less
// endpoint, host:port, a trailing dot and an unreadable host are refused under
// local-only; an empty endpoint (a provider with none) is not an endpoint.
func TestCheckURLDoesNotFailOpen(t *testing.T) {
	t.Setenv(EnvVar, "1")
	Set(false)
	for _, u := range []string{"rysh.ai/v1", "rysh.ai:443", "rysh.ai.", "https://rysh.ai./v1", "api.letchat.ai.:8443/x", "http://[::1", "https://"} {
		if err := CheckURL("provider", u); err == nil {
			t.Errorf("%q allowed", u)
		}
	}
	for _, u := range []string{"", "api.anthropic.com/v1", "https://api.anthropic.com./v1", "127.0.0.1:11434/v1"} {
		if err := CheckURL("provider", u); err != nil {
			t.Errorf("%q refused: %v", u, err)
		}
	}
}
