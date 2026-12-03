// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/cron"
)

// newTicketFixture serves three triggers sharing one synthetic secret: "gh"
// (GitHub Issues), "lin" (Linear) and "gh-push" (generic, no spec).
func newTicketFixture(t *testing.T) *handlerFixture {
	t.Helper()
	f := newFixture(t)
	f.now = linNow
	f.h.Secret = func(name string) ([]byte, bool) {
		switch name {
		case "gh", "lin", "gh-push":
			return f.secret, true
		}
		return nil, false
	}
	f.h.Spec = func(name string) (Spec, bool) {
		switch name {
		case "gh":
			return Spec{Source: SourceGitHubIssues, Label: "agent"}, true
		case "lin":
			return Spec{Source: SourceLinear, Label: "agent"}, true
		}
		return Spec{}, false
	}
	return f
}

func linearSig(secret, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

func statusOf(t *testing.T, body []byte) string {
	t.Helper()
	var m map[string]string
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("answer is not JSON: %q", body)
	}
	return m["status"]
}

func TestTicketHTTPLinearFires(t *testing.T) {
	f := newTicketFixture(t)
	body := linPayload("create", "Issue", "ENG", map[string]string{"l1": "agent"}, []string{"l1"}, nil, linNow)
	rec := f.post(t, "/t/lin", body, map[string]string{LinearSignatureHeader: linearSig(f.secret, body), LinearDeliveryHeader: "d-1"})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("code = %d %s", rec.Code, rec.Body)
	}
	if f.firer.count() != 1 {
		t.Fatalf("fires = %d", f.firer.count())
	}
	got := f.firer.calls[0]
	if got.Ticket == nil || got.Ticket.Ref != "ENG-42" || got.DeliveryID != "d-1" {
		t.Fatalf("fire request = %+v", got)
	}
}

func TestTicketHTTPLinearRefusesOtherSchemesAndStaleDeliveries(t *testing.T) {
	f := newTicketFixture(t)
	a := map[string]string{"l1": "agent"}
	body := linPayload("create", "Issue", "ENG", a, []string{"l1"}, nil, linNow)
	for name, hdr := range map[string]map[string]string{
		"rysh header":   {SignatureHeader: Sign(f.secret, body)},
		"github header": {GitHubSignatureHeader: Sign(f.secret, body)},
		"bad hex":       {LinearSignatureHeader: linearSig([]byte("other"), body)},
		"none":          {},
	} {
		if rec := f.post(t, "/t/lin", body, hdr); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: code = %d, want 401", name, rec.Code)
		}
	}
	stale := linPayload("create", "Issue", "ENG", a, []string{"l1"}, nil, linNow.Add(-2*time.Minute))
	if rec := f.post(t, "/t/lin", stale, map[string]string{LinearSignatureHeader: linearSig(f.secret, stale)}); rec.Code != http.StatusUnauthorized {
		t.Errorf("stale: code = %d, want 401", rec.Code)
	}
	if f.firer.count() != 0 {
		t.Fatalf("fired %d times", f.firer.count())
	}
}

func TestTicketHTTPIgnoredNeverFires(t *testing.T) {
	f := newTicketFixture(t)
	c := linPayload("create", "Comment", "ENG", map[string]string{"l1": "agent"}, []string{"l1"}, nil, linNow)
	rec := f.post(t, "/t/lin", c, map[string]string{LinearSignatureHeader: linearSig(f.secret, c), LinearDeliveryHeader: "d-2"})
	if rec.Code != http.StatusOK || statusOf(t, rec.Body.Bytes()) != StatusIgnored {
		t.Fatalf("comment: %d %s", rec.Code, rec.Body)
	}
	ping := []byte(`{"zen":"Keep it logically awesome."}`)
	rec = f.post(t, "/t/gh", ping, map[string]string{GitHubSignatureHeader: Sign(f.secret, ping), GitHubEventHeader: "ping"})
	if rec.Code != http.StatusOK || statusOf(t, rec.Body.Bytes()) != StatusIgnored {
		t.Fatalf("ping: %d %s", rec.Code, rec.Body)
	}
	if f.firer.count() != 0 {
		t.Fatalf("fired %d times", f.firer.count())
	}
	// An ignored delivery does not burn the rate slot: a matching one right
	// after still fires.
	ok := ghPayload("labeled", "agent", "maint", "rando", "NONE", "agent")
	rec = f.post(t, "/t/gh", ok, map[string]string{GitHubSignatureHeader: Sign(f.secret, ok), GitHubEventHeader: "issues"})
	if rec.Code != http.StatusAccepted || f.firer.count() != 1 {
		t.Fatalf("after ignored: %d %s, fires %d", rec.Code, rec.Body, f.firer.count())
	}
}

func TestTicketHTTPGitHubBadSignatureBeforeParsing(t *testing.T) {
	f := newTicketFixture(t)
	body := ghPayload("labeled", "agent", "maint", "rando", "NONE", "agent")
	rec := f.post(t, "/t/gh", body, map[string]string{GitHubSignatureHeader: Sign([]byte("other"), body), GitHubEventHeader: "issues"})
	if rec.Code != http.StatusUnauthorized || f.firer.count() != 0 {
		t.Fatalf("code = %d, fires %d", rec.Code, f.firer.count())
	}
}

func TestTicketHTTPGenericTriggerUnchanged(t *testing.T) {
	f := newTicketFixture(t)
	body := []byte(`{"action":"labeled"}`)
	rec := f.post(t, "/t/gh-push", body, f.signed(body))
	if rec.Code != http.StatusAccepted || f.firer.count() != 1 || f.firer.calls[0].Ticket != nil {
		t.Fatalf("generic: %d %s %+v", rec.Code, rec.Body, f.firer.calls)
	}
	if f.firer.result.Status != cron.StatusOK {
		t.Fatal("fixture changed")
	}
}
