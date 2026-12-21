// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/usage"
)

// Cheap-model routing (ROUTE, sprint 0.2.30 phase D).
//
// A rule sends a SMALL request to a cheaper model of the SAME dialect: the
// model name in the body is rewritten before the upstream call, and nothing
// else in the body changes. This is the seam models.go names (targetsFor
// turns the routed request into its attempt list, so failover still works).
//
// What keeps it safe:
//   - Same dialect only. A rule whose target is another provider's model is
//     refused when installed, and so is the whole list: the credential for one
//     provider must never travel with a request to another.
//   - Only dialects that name the model in the body (not gemini, which names
//     it in the URL path).
//   - Every rule needs a size bound, so "route everything" cannot be written.
//   - The routed model must pass the model allowlist; when it does not, the
//     request goes to the model the pane asked for.
//   - A subscription (OAuth) request is never routed: the plan, not the
//     operator, decides which models it may call.
//   - A body with two top-level "model" keys is never routed.
//   - The audit line names the requested model and the rule.

type routingRule struct {
	name     string
	dialect  string
	from     []string
	to       string
	maxOut   int
	maxBytes int
	noTools  bool
}

type routingRules struct {
	rules []routingRule
	// parseCap: a body longer than this is never read (the largest byte bound
	// when every rule has one, else routingParseLimit).
	parseCap int
}

// routingParseLimit: no body larger than this is read for routing, whatever
// the rules say (row 16122: a size bound before the parse).
const routingParseLimit = 1 << 20

// routingParses counts the bodies read for routing (a test sees that a size
// bound is checked before the parse).
var routingParses atomic.Int64

// SetRoutingPolicy hands routing the org policy's managed models (row 16122):
// a request asking for the managed default_model is never routed, and with
// models_allowed set the routed model must be listed there.
func (s *Server) SetRoutingPolicy(defaultModel string, modelsAllowed []string) {
	if strings.TrimSpace(defaultModel) == "" && modelsAllowed == nil {
		s.routePolicy.Store(nil)
		return
	}
	p := &routePolicy{pinned: strings.TrimSpace(defaultModel)}
	if modelsAllowed != nil {
		p.allowed = append([]string{}, modelsAllowed...)
	}
	s.routePolicy.Store(p)
}

// RoutingPolicy is what SetRoutingPolicy installed: the pinned default model
// ("" none) and models_allowed (nil any).
func (s *Server) RoutingPolicy() (pinned string, allowed []string) {
	p := s.routePolicy.Load()
	if p == nil {
		return "", nil
	}
	if p.allowed != nil {
		allowed = append(make([]string, 0, len(p.allowed)), p.allowed...)
	}
	return p.pinned, allowed
}

// routePolicy is the org policy's say over routing (SetRoutingPolicy).
type routePolicy struct {
	pinned  string   // managed default_model; "" none
	allowed []string // managed models_allowed; nil any
}

// policyModelIs: a policy model entry names model as its API id or as
// <provider>/<model> (as managedModelAllowed reads them).
func policyModelIs(entry, model string) bool {
	return strings.EqualFold(entry, model) || strings.HasSuffix(strings.ToLower(entry), "/"+strings.ToLower(model))
}

// allows reports whether a request asking for from may be routed to to.
func (p *routePolicy) allows(from, to string) bool {
	if p == nil {
		return true
	}
	if p.pinned != "" && policyModelIs(p.pinned, from) {
		return false
	}
	if p.allowed == nil {
		return true
	}
	for _, m := range p.allowed {
		if policyModelIs(m, to) {
			return true
		}
	}
	return false
}

// routableDialects name the model in the request body.
var routableDialects = map[string]bool{"anthropic": true, "openai": true, "xai": true}

// modelDialect is the dialect a model name belongs to, by its family prefix;
// "" when unknown (refused: a rule may not guess).
func modelDialect(model string) string {
	m := strings.ToLower(model)
	switch {
	case strings.HasPrefix(m, "claude-"):
		return "anthropic"
	case strings.HasPrefix(m, "gpt-"), strings.HasPrefix(m, "chatgpt-"),
		strings.HasPrefix(m, "o1"), strings.HasPrefix(m, "o3"), strings.HasPrefix(m, "o4"):
		return "openai"
	case strings.HasPrefix(m, "grok-"):
		return "xai"
	case strings.HasPrefix(m, "gemini-"):
		return "gemini"
	}
	return ""
}

// newRoutingRules checks and installs rules; nil when there are none.
func newRoutingRules(rules []config.ProxyRoutingRule) (*routingRules, error) {
	if len(rules) == 0 {
		return nil, nil
	}
	out := &routingRules{}
	allBytes := true
	for i, r := range rules {
		label := r.Name
		if label == "" {
			label = "#" + strconv.Itoa(i+1)
		}
		d := strings.ToLower(strings.TrimSpace(r.Dialect))
		to := strings.TrimSpace(r.To)
		switch {
		case d == "":
			return nil, fmt.Errorf("routing rule %s: no dialect", label)
		case !routableDialects[d]:
			return nil, fmt.Errorf("routing rule %s: dialect %q names its model outside the body; routing supports anthropic, openai and xai", label, d)
		case to == "":
			return nil, fmt.Errorf("routing rule %s: no target model", label)
		case modelDialect(to) != d:
			return nil, fmt.Errorf("routing rule %s: %q is not a %s model; a rule may not change the provider", label, to, d)
		case r.MaxOutputTokens <= 0 && r.MaxBodyBytes <= 0:
			return nil, fmt.Errorf("routing rule %s: needs max_output_tokens or max_body_bytes (only small requests are routed)", label)
		case r.MaxOutputTokens < 0 || r.MaxBodyBytes < 0:
			return nil, fmt.Errorf("routing rule %s: a negative bound", label)
		}
		from := normalizePatterns(r.From)
		if len(from) == 0 {
			return nil, fmt.Errorf("routing rule %s: no from models", label)
		}
		out.rules = append(out.rules, routingRule{name: label, dialect: d, from: from, to: to,
			maxOut: r.MaxOutputTokens, maxBytes: r.MaxBodyBytes, noTools: r.NoTools})
		if r.MaxBodyBytes <= 0 {
			allBytes = false
		} else if r.MaxBodyBytes > out.parseCap {
			out.parseCap = r.MaxBodyBytes
		}
	}
	if !allBytes || out.parseCap > routingParseLimit {
		out.parseCap = routingParseLimit
	}
	return out, nil
}

// SetRoutingRules installs the routing rules. An unsafe rule refuses the whole
// list: routing stays off and the error says why.
func (s *Server) SetRoutingRules(rules []config.ProxyRoutingRule) error {
	rr, err := newRoutingRules(rules)
	if err != nil {
		s.routing = nil
		return err
	}
	s.routing = rr
	return nil
}

// subscriptionBearer reports whether the request authenticates with a Claude
// subscription OAuth token (by its prefix only, as account.go does).
func subscriptionBearer(r *http.Request) bool {
	return strings.HasPrefix(r.Header.Get("Authorization"), "Bearer "+claudeOAuthPrefix)
}

// apply returns body with its model rewritten by the first matching rule, the
// model asked for, the routed model and the rule's name; ok false leaves body
// as it is.
func (rr *routingRules) apply(dialect string, body []byte) (out []byte, from, to, rule string, ok bool) {
	if rr == nil || len(body) > rr.parseCap {
		return body, "", "", "", false // size bound before the parse
	}
	req, okBody := readRoutable(body)
	if !okBody {
		return body, "", "", "", false
	}
	name := strings.ToLower(req.model)
	for _, r := range rr.rules {
		if r.dialect != dialect {
			continue
		}
		if _, hit := matchAny(r.from, name); !hit || strings.EqualFold(req.model, r.to) {
			continue
		}
		if r.maxBytes > 0 && len(body) > r.maxBytes {
			continue
		}
		if r.maxOut > 0 && (req.maxOut <= 0 || req.maxOut > r.maxOut) {
			continue
		}
		if r.noTools && req.tools {
			continue
		}
		q, _ := json.Marshal(r.to)
		nb := make([]byte, 0, len(body)+len(q))
		nb = append(nb, body[:req.start]...)
		nb = append(nb, q...)
		nb = append(nb, body[req.end:]...)
		return nb, req.model, r.to, r.name, true
	}
	return body, "", "", "", false
}

// routable is what a rule reads from a request body.
type routable struct {
	model      string
	start, end int // the byte range of the model's JSON string
	maxOut     int
	tools      bool
}

// readRoutable reads the top-level keys a rule needs. It fails (no routing)
// on anything but one top-level JSON object with exactly one string "model".
func readRoutable(body []byte) (routable, bool) {
	var r routable
	routingParses.Add(1)
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return r, false
	}
	models := 0
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return r, false
		}
		key, _ := kt.(string)
		keyEnd := int(dec.InputOffset())
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return r, false
		}
		switch key {
		case "model":
			models++
			var m string
			if json.Unmarshal(raw, &m) != nil || m == "" {
				return r, false
			}
			end := int(dec.InputOffset())
			i := bytes.IndexByte(body[keyEnd:end], '"')
			if i < 0 {
				return r, false
			}
			r.model, r.start, r.end = m, keyEnd+i, end
		case "max_tokens", "max_completion_tokens", "max_output_tokens":
			n, err := strconv.Atoi(string(bytes.TrimSpace(raw)))
			if err != nil {
				return r, false
			}
			if r.maxOut <= 0 || n > r.maxOut {
				r.maxOut = n // the largest one named decides
			}
		case "tools", "functions":
			t := bytes.TrimSpace(raw)
			if !bytes.Equal(t, []byte("null")) && !bytes.Equal(t, []byte("[]")) {
				r.tools = true
			}
		}
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return r, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return r, false // trailing bytes after the object
	}
	return r, models == 1
}

// routedSaving is a routed call's list price at the model asked for minus its
// list price at the model used, never below 0; 0 when either is unpriced
// (ROUTE step 2). An estimate, never billing.
func routedSaving(asked, used string, u Usage) int64 {
	if asked == "" || used == "" {
		return 0
	}
	a, okA := usage.CostMicroUSD(asked, u.InTokens, u.OutTokens, u.CacheRead, u.CacheWrite)
	b, okB := usage.CostMicroUSD(used, u.InTokens, u.OutTokens, u.CacheRead, u.CacheWrite)
	if !okA || !okB || a <= b {
		return 0
	}
	return a - b
}
