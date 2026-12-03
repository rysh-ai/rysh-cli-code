// SPDX-License-Identifier: Apache-2.0

package limits

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

// The 402 every rysh-server plan refusal answers (design 098 §5). Only the
// structured fields are read: the line is built from them, so the server's
// English "error" never reaches a pane and no client parses it.
type refusalBody struct {
	UpgradeURL   string `json:"upgrade_url"`
	Code         string `json:"code"`
	Entitlement  string `json:"entitlement"`
	Plan         string `json:"plan"`
	RequiredPlan string `json:"required_plan"`
	Limit        int64  `json:"limit"`
	Current      int64  `json:"current"`
	Period       string `json:"period"`
}

// refusalIdent is what a key, plan or period id may look like; anything else
// makes the body unrecognised rather than printed.
var refusalIdent = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

// maxRefusalLink caps the upgrade link shown in a line.
const maxRefusalLink = 300

// RefusalLine turns a rysh-server 402 body into one line: what was refused,
// which plan, and the upgrade link. ok is false for anything that is not a
// design-098 body (an older 402, another service, a malformed field), and the
// caller keeps its own text. serverURL resolves a relative link; with none, a
// relative link is left out.
func RefusalLine(serverURL string, body []byte) (string, bool) {
	var b refusalBody
	if json.Unmarshal(body, &b) != nil {
		return "", false
	}
	if !refusalIdent.MatchString(b.Entitlement) || !refusalIdent.MatchString(b.Plan) ||
		(b.RequiredPlan != "" && !refusalIdent.MatchString(b.RequiredPlan)) ||
		(b.Period != "" && !refusalIdent.MatchString(b.Period)) ||
		b.Limit < 0 || b.Current < 0 {
		return "", false
	}
	what := strings.ReplaceAll(b.Entitlement, "_", " ")
	var line string
	switch b.Code {
	case "plan_required":
		line = fmt.Sprintf("%s is not on the %s plan", what, b.Plan)
		if b.RequiredPlan != "" && b.RequiredPlan != b.Plan {
			line += " (needs " + b.RequiredPlan + ")"
		}
	case "limit_reached":
		in := ""
		if b.Period != "" {
			in = " this " + b.Period
		}
		line = fmt.Sprintf("%s limit reached (%d/%d%s on the %s plan", what, b.Current, b.Limit, in, b.Plan)
		if b.RequiredPlan != "" && b.RequiredPlan != b.Plan {
			line += "; " + b.RequiredPlan + " raises it"
		}
		line += ")"
	case "over_limit":
		line = fmt.Sprintf("%s is over the %s plan's limit (%d/%d); read-only until you upgrade or go under it", what, b.Plan, b.Current, b.Limit)
	case "trial_ended":
		line = "the trial has ended; " + what
		if b.RequiredPlan != "" {
			line += " needs the " + b.RequiredPlan + " plan"
		} else {
			line += " is not on the " + b.Plan + " plan"
		}
	default:
		return "", false
	}
	if link := refusalLink(serverURL, b.UpgradeURL); link != "" {
		line += " — upgrade at " + link
	}
	return line, true
}

// refusalLink resolves the server's upgrade link and keeps it only when it is
// a plain http(s) URL with a host: no spaces, no control runes, not too long.
func refusalLink(serverURL, raw string) string {
	// A link with any other scheme (javascript:, ftp:) is not a relative path
	// to join onto the server; it is dropped.
	if r, err := url.Parse(strings.TrimSpace(raw)); err != nil || (r.Scheme != "" && r.Scheme != "https" && r.Scheme != "http") {
		return ""
	}
	link := resolveUpgradeURL(serverURL, raw)
	if link == "" || len(link) > maxRefusalLink || strings.IndexFunc(link, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || r > unicode.MaxASCII
	}) >= 0 {
		return ""
	}
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	return link
}

// PlanRefusal is a 402 from rysh-server as one line (RefusalLine).
type PlanRefusal struct{ Line string }

func (e *PlanRefusal) Error() string { return e.Line }

// StatusCode is the HTTP status the refusal came with.
func (e *PlanRefusal) StatusCode() int { return http.StatusPaymentRequired }

// RefusalError is RefusalLine as an error, or nil when the body is not
// recognised (the caller keeps its own text).
func RefusalError(serverURL string, body []byte) error {
	if line, ok := RefusalLine(serverURL, body); ok {
		return &PlanRefusal{Line: line}
	}
	return nil
}
