// SPDX-License-Identifier: Apache-2.0

package limits

import (
	"encoding/json"
	"testing"
)

// T1b: the Team test reads the existing GET /api/resource/limits
// (server-core 09:00Z): entitlements.product "rysh" and plan team or
// enterprise. An absent or null block is NOT Team (fail closed).
func TestTeamFromLimits(t *testing.T) {
	for body, want := range map[string]bool{
		`{"plan_name":"Team","entitlements":{"product":"rysh","plan":"team"}}`: true,
		`{"entitlements":{"product":"rysh","plan":"enterprise"}}`:              true,
		`{"entitlements":{"product":"rysh","plan":"solo"}}`:                    false,
		`{"entitlements":{"product":"rysh","plan":"free"}}`:                    false,
		`{"entitlements":{"product":"heymates","plan":"team"}}`:                false,
		`{"entitlements":null}`:                                                false,
		`{"plan_name":"team"}`:                                                 false,
		`{"entitlements":{"product":"rysh","plan":"Team"}}`:                    false,
	} {
		var l ResourceLimits
		if err := json.Unmarshal([]byte(body), &l); err != nil {
			t.Fatal(err)
		}
		if got := l.Team(); got != want {
			t.Errorf("%s: Team = %v, want %v", body, got, want)
		}
	}
	var nilLimits *ResourceLimits
	if nilLimits.Team() {
		t.Error("no limits read is not Team")
	}
}
