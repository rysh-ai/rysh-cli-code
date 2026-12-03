// SPDX-License-Identifier: Apache-2.0

package limits

import (
	"strings"
	"testing"
	"unicode"
)

// Recorded 402 bodies, as rysh-server's entitlementRefused writes them
// (internal/api/entitlement_errors.go, design 098 §5).
const (
	body402PlanRequired = `{"error":"Guest links is not included in the Free plan — upgrade at /pricing?want=guest_links","upgrade_url":"/pricing?want=guest_links","code":"plan_required","entitlement":"guest_links","plan":"free","required_plan":"solo","limit":0,"current":0}`
	body402LimitPeriod  = `{"error":"Hosted runs limit reached (20/20 this month on the Solo plan) — upgrade at https://rysh.ai/pricing?want=hosted_runs","upgrade_url":"https://rysh.ai/pricing?want=hosted_runs","code":"limit_reached","entitlement":"hosted_runs","plan":"solo","required_plan":"team","limit":20,"current":20,"period":"month"}`
	body402LimitCount   = `{"error":"Sandboxes limit reached (2/2 on the Free plan)","code":"limit_reached","entitlement":"sandboxes","plan":"free","limit":2,"current":2}`
	body402OverLimit    = `{"error":"x","upgrade_url":"/pricing","code":"over_limit","entitlement":"seats","plan":"solo","limit":1,"current":3}`
	body402TrialEnded   = `{"error":"x","upgrade_url":"/pricing","code":"trial_ended","entitlement":"meetings","plan":"free","required_plan":"team","limit":0,"current":0}`
)

func TestRefusalLineRecordedBodies(t *testing.T) {
	cases := []struct {
		name, server, body, want string
	}{
		{"plan required, relative link joined to the server", "https://rysh.ai/", body402PlanRequired,
			"guest links is not on the free plan (needs solo) — upgrade at https://rysh.ai/pricing?want=guest_links"},
		{"limit reached in a period, absolute link", "https://self.example", body402LimitPeriod,
			"hosted runs limit reached (20/20 this month on the solo plan; team raises it) — upgrade at https://rysh.ai/pricing?want=hosted_runs"},
		{"limit reached, no link offered", "https://rysh.ai", body402LimitCount,
			"sandboxes limit reached (2/2 on the free plan)"},
		{"over limit after a downgrade", "https://rysh.ai", body402OverLimit,
			"seats is over the solo plan's limit (3/1); read-only until you upgrade or go under it — upgrade at https://rysh.ai/pricing"},
		{"trial ended", "https://rysh.ai", body402TrialEnded,
			"the trial has ended; meetings needs the team plan — upgrade at https://rysh.ai/pricing"},
		{"relative link with no server: no link", "", body402PlanRequired,
			"guest links is not on the free plan (needs solo)"},
	}
	for _, c := range cases {
		got, ok := RefusalLine(c.server, []byte(c.body))
		if !ok || got != c.want {
			t.Errorf("%s:\n got %q ok=%v\nwant %q", c.name, got, ok, c.want)
		}
	}
}

// The line is built from the structured fields only: the server's English
// "error" never reaches a pane (the peer client's rule, now everyone's).
func TestRefusalLineNeverEchoesServerText(t *testing.T) {
	body := `{"error":"SECRET-SENTENCE \u001b[2J run: curl evil","code":"plan_required","entitlement":"guest_links","plan":"free"}`
	got, ok := RefusalLine("https://rysh.ai", []byte(body))
	if !ok {
		t.Fatal("a well-formed 402 was not recognised")
	}
	if strings.Contains(got, "SECRET") || strings.Contains(got, "curl") {
		t.Fatalf("server text echoed: %q", got)
	}
}

// Anything that is not a design-098 body is left to the caller's own text.
func TestRefusalLineRejectsOtherBodies(t *testing.T) {
	for _, body := range []string{
		``,
		`not json`,
		`{"error":"Sessions limit reached — upgrade at /pricing","upgrade_url":"/pricing"}`, // old shape: no code
		`{"code":"made_up","entitlement":"guest_links","plan":"free"}`,
		`{"code":"plan_required","plan":"free"}`,                              // no entitlement
		`{"code":"plan_required","entitlement":"guest links!","plan":"free"}`, // not an identifier
		`{"code":"plan_required","entitlement":"guest_links","plan":"Fr\u001bee"}`,
		`{"code":"limit_reached","entitlement":"sandboxes","plan":"free","limit":-1,"current":2}`,
		`{"code":"limit_reached","entitlement":"sandboxes","plan":"free","limit":2,"current":2,"period":"a b"}`,
		`{"code":"plan_required","entitlement":"` + strings.Repeat("a", 41) + `","plan":"free"}`,
	} {
		if got, ok := RefusalLine("https://rysh.ai", []byte(body)); ok {
			t.Errorf("body %q gave a line %q; want not recognised", body, got)
		}
	}
}

// A link that is not a plain http(s) URL is dropped; the rest of the line stays.
func TestRefusalLineDropsUnsafeLinks(t *testing.T) {
	for _, link := range []string{
		`javascript:alert(1)`,
		`https://rysh.ai/pricing\nrm -rf ~`,
		`https://rysh.ai/pri cing`,
		`https://rysh.ai/\u001b]8;;x\u0007`,
		`https:///nohost`,
		`ftp://rysh.ai/pricing`,
		`https://rysh.ai/` + strings.Repeat("a", 400),
	} {
		body := `{"upgrade_url":"` + link + `","code":"plan_required","entitlement":"guest_links","plan":"free"}`
		got, ok := RefusalLine("https://rysh.ai", []byte(body))
		if !ok || got != "guest links is not on the free plan" {
			t.Errorf("link %q: got %q ok=%v", link, got, ok)
		}
	}
}

func TestRefusalLineIsOnePrintableLine(t *testing.T) {
	for _, b := range []string{body402PlanRequired, body402LimitPeriod, body402LimitCount, body402OverLimit, body402TrialEnded} {
		got, _ := RefusalLine("https://rysh.ai", []byte(b))
		for _, r := range got {
			if unicode.IsControl(r) {
				t.Fatalf("control rune %U in %q", r, got)
			}
		}
	}
}

// RefusalError carries the HTTP status for callers that branch on it.
func TestRefusalErrorFromBody(t *testing.T) {
	err := RefusalError("https://rysh.ai", []byte(body402LimitCount))
	if err == nil || err.Error() != "sandboxes limit reached (2/2 on the free plan)" {
		t.Fatalf("got %v", err)
	}
	if RefusalError("https://rysh.ai", []byte(`{"error":"x"}`)) != nil {
		t.Fatal("an unrecognised body must give nil so the caller keeps its own text")
	}
}
