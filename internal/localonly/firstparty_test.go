// SPDX-License-Identifier: Apache-2.0

package localonly

import (
	"strings"
	"testing"
)

// E9-3 (security-lead ledger 434): a provider endpoint on a first-party gateway
// (rysh.ai, letchat.ai) is rysh's server, so local-only refuses it.
func TestCheckURLFirstParty(t *testing.T) {
	t.Setenv(EnvVar, "1")
	Set(false)
	for _, u := range []string{"https://rysh.ai/v1", "https://api.rysh.ai/anthropic", "https://LETCHAT.ai", "https://gw.letchat.ai:443/x"} {
		if err := CheckURL("provider", u); err == nil || !strings.Contains(err.Error(), "local-only") {
			t.Errorf("%s allowed: %v", u, err)
		}
	}
	for _, u := range []string{"https://api.anthropic.com", "http://127.0.0.1:11434/v1", "https://notrysh.ai", "https://rysh.ai.evil.example"} {
		if err := CheckURL("provider", u); err != nil {
			t.Errorf("%s refused: %v", u, err)
		}
	}
	t.Setenv(EnvVar, "")
	if err := CheckURL("provider", "https://rysh.ai"); err != nil {
		t.Errorf("local-only off, refused: %v", err)
	}
}

// E9-4: ON wins. A config true is never turned off by RYSH_LOCAL_ONLY=0.
func TestOnWins(t *testing.T) {
	t.Cleanup(func() { Set(false) })
	Set(true)
	for _, v := range []string{"0", "false", "off", ""} {
		t.Setenv(EnvVar, v)
		if !Enabled() {
			t.Errorf("env %q turned off a config true", v)
		}
	}
}
