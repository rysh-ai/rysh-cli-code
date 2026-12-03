// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"

	"gopkg.in/yaml.v3"
)

// The browser pane (design 120). The section is optional:
//
//	browser:
//	  port_forward: false   # org AND project; default off
//
// In S2 only port_forward binds: whether POST /api/ports/forward (the web
// UI's Ports panel, by a ports-scope device) may serve a pane's port to
// another device. S3 adds the pane browser's network, egress: open (the
// default), allowlist (with allow:) or off, and agent_access (default yes).
// The org file can only narrow. A policy that failed to load forwards
// nothing, has egress off and no agent access.

// BrowserSpec is the browser: section as written.
type BrowserSpec struct {
	PortForward *bool    `yaml:"port_forward"`
	Egress      *string  `yaml:"egress"`
	Allow       []string `yaml:"allow"`
	AgentAccess *bool    `yaml:"agent_access"`
	set         bool
}

// BrowserRules is the resolved browser policy.
type BrowserRules struct {
	PortForward bool
	// Egress is the pane browser's network (S3): open, allowlist or off.
	Egress string
	// Allow is the allowlist when Egress is allowlist.
	Allow []string
	// AgentAccess lets an agent drive the pane browser.
	AgentAccess bool
	// Reason is set when forwarding is off because the policy failed to load.
	Reason string
}

func parseBrowser(node *yaml.Node) (BrowserSpec, error) {
	var spec BrowserSpec
	if node == nil || node.Kind == 0 {
		return spec, nil
	}
	if node.Kind != yaml.MappingNode {
		return spec, errors.New("browser: must be a mapping (port_forward, egress, allow, agent_access)")
	}
	raw, err := yaml.Marshal(node)
	if err != nil {
		return spec, fmt.Errorf("browser: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&spec); err != nil && !errors.Is(err, io.EOF) {
		return BrowserSpec{}, fmt.Errorf("browser: %w", err)
	}
	if spec.Egress != nil {
		if _, ok := egressRank[*spec.Egress]; !ok {
			return BrowserSpec{}, fmt.Errorf("browser: egress must be open, allowlist or off, not %q", *spec.Egress)
		}
	}
	spec.set = true
	return spec, nil
}

// BrowserRules resolves the browser policy. port_forward needs a yes from
// every file that has a browser: section, and at least one.
func (p *Policy) BrowserRules() BrowserRules {
	if p == nil {
		return BrowserRules{Egress: "off"}
	}
	if p.Err != nil {
		return BrowserRules{Egress: "off", Reason: "the policy failed to load (fail-closed); fix it and run ##policy reload"}
	}
	fwd, said := true, false
	for _, s := range []BrowserSpec{p.Browser, p.OrgBrowser} {
		if s.PortForward != nil {
			said = true
			fwd = fwd && *s.PortForward
		} else if s.set {
			fwd = false
		}
	}
	r := BrowserRules{PortForward: said && fwd, Egress: "open", AgentAccess: true}
	var lists [][]string
	for _, s := range []BrowserSpec{p.Browser, p.OrgBrowser} {
		if s.AgentAccess != nil && !*s.AgentAccess {
			r.AgentAccess = false
		}
		if s.Egress == nil {
			continue
		}
		if egressRank[*s.Egress] < egressRank[r.Egress] {
			r.Egress = *s.Egress
		}
		if *s.Egress == "allowlist" {
			lists = append(lists, s.Allow)
		}
	}
	if r.Egress == "allowlist" {
		r.Allow = lists[0]
		for _, l := range lists[1:] {
			r.Allow = intersectAllow(r.Allow, l)
		}
	}
	return r
}

// egressRank orders the egress modes from the strictest.
var egressRank = map[string]int{"off": 0, "allowlist": 1, "open": 2}

// intersectAllow keeps the names both lists allow, each as the narrower of
// the two entries that allow it ("*.github.com" and "api.github.com" keep
// "api.github.com").
func intersectAllow(a, b []string) []string {
	var out []string
	add := func(n string) {
		for _, o := range out {
			if o == n {
				return
			}
		}
		out = append(out, n)
	}
	for _, x := range a {
		for _, y := range b {
			switch {
			case x == y:
				add(x)
			case allowCovers(y, x):
				add(x)
			case allowCovers(x, y):
				add(y)
			}
		}
	}
	return out
}

// allowCovers reports whether entry wide allows every name entry narrow does.
func allowCovers(wide, narrow string) bool {
	suffix, ok := strings.CutPrefix(wide, "*.")
	if !ok {
		return false
	}
	n := strings.TrimPrefix(narrow, "*.")
	return strings.HasSuffix(n, "."+suffix)
}

func (p *Policy) browserSummary() string {
	if !p.Browser.set && !p.OrgBrowser.set {
		return ""
	}
	r := p.BrowserRules()
	return fmt.Sprintf("  browser:       port_forward=%v egress=%s agent_access=%v\n", r.PortForward, r.Egress, r.AgentAccess)
}
