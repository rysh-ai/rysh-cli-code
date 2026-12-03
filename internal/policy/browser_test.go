// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"strings"
	"testing"
)

// Design 120 S2: browser.port_forward is off unless a file turns it on, and
// every file that has a browser: section must say yes (org AND project).
func TestBrowserPortForwardOffByDefault(t *testing.T) {
	if Load(t.TempDir()).BrowserRules().PortForward {
		t.Fatal("port_forward is on with no policy file")
	}
	var nilPolicy *Policy
	if nilPolicy.BrowserRules().PortForward {
		t.Fatal("nil policy allows port forwarding")
	}
	p := Load(writeMemoryPolicy(t, "browser:\n  port_forward: true\n"))
	if p.Err != nil || !p.BrowserRules().PortForward {
		t.Fatalf("browser.port_forward: true gave %+v (err %v)", p.BrowserRules(), p.Err)
	}
	if !strings.Contains(p.Summary(), "port_forward=true") {
		t.Fatalf("##policy summary does not show browser:\n%s", p.Summary())
	}
}

func TestBrowserSectionFailsClosed(t *testing.T) {
	for name, doc := range map[string]string{
		"unknown key": "browser:\n  port_forward: true\n  open: true\n",
		"not a bool":  "browser:\n  port_forward: sometimes\n",
		"not a map":   "browser: yes\n",
	} {
		p := Load(writeMemoryPolicy(t, doc))
		if p.Err == nil {
			t.Errorf("%s: no error", name)
		}
		if r := p.BrowserRules(); r.PortForward || r.Reason == "" {
			t.Errorf("%s: broken policy gave %+v, want forwarding off with a reason", name, r)
		}
	}
}

func TestBrowserPortForwardNeedsOrgAndProject(t *testing.T) {
	load := func(doc string) *Policy {
		if doc == "" {
			return Load(t.TempDir())
		}
		return Load(writeMemoryPolicy(t, doc))
	}
	yes, no := "browser:\n  port_forward: true\n", "browser:\n  port_forward: false\n"
	for _, c := range []struct {
		org, proj string
		want      bool
	}{
		{yes, yes, true},
		{yes, no, false},
		{no, yes, false},
		{"", yes, true},
		{yes, "", true},
		{"browser: {}\n", yes, false}, // an org browser: section that does not say yes
	} {
		if got := Merge(load(c.org), load(c.proj)).BrowserRules().PortForward; got != c.want {
			t.Errorf("org %q project %q: port_forward = %v, want %v", c.org, c.proj, got, c.want)
		}
	}
}

// Design 120 S3: browser.egress (open | allowlist | off), browser.allow and
// browser.agent_access. The org file can only narrow: the strictest egress
// wins, two allowlists keep only what both allow, and agent_access needs a
// yes (or silence) from every file. A broken file is egress off and no agent.
func TestBrowserEgressDefaultsAndFailClosed(t *testing.T) {
	if r := Load(t.TempDir()).BrowserRules(); r.Egress != "open" || !r.AgentAccess {
		t.Errorf("no policy file: %+v, want egress open and agent access (as before S3)", r)
	}
	var nilPolicy *Policy
	if r := nilPolicy.BrowserRules(); r.Egress != "off" || r.AgentAccess {
		t.Errorf("nil policy: %+v, want egress off, no agent", r)
	}
	for name, doc := range map[string]string{
		"bad mode":       "browser:\n  egress: sideways\n",
		"allow not list": "browser:\n  egress: allowlist\n  allow: github.com\n",
		"agent not bool": "browser:\n  agent_access: maybe\n",
	} {
		p := Load(writeMemoryPolicy(t, doc))
		if p.Err == nil {
			t.Errorf("%s: no error", name)
		}
		if r := p.BrowserRules(); r.Egress != "off" || r.AgentAccess || r.Reason == "" {
			t.Errorf("%s: broken policy gave %+v, want egress off, no agent, a reason", name, r)
		}
	}
	p := Load(writeMemoryPolicy(t, "browser:\n  egress: allowlist\n  allow: [docs.example.com, \"*.github.com\"]\n  agent_access: false\n"))
	r := p.BrowserRules()
	if p.Err != nil || r.Egress != "allowlist" || r.AgentAccess || strings.Join(r.Allow, ",") != "docs.example.com,*.github.com" {
		t.Errorf("allowlist file: %+v (err %v)", r, p.Err)
	}
	if !strings.Contains(p.Summary(), "egress=allowlist") {
		t.Errorf("##policy summary does not show the egress mode:\n%s", p.Summary())
	}
}

func TestBrowserEgressOrgOnlyNarrows(t *testing.T) {
	load := func(doc string) *Policy {
		if doc == "" {
			return Load(t.TempDir())
		}
		return Load(writeMemoryPolicy(t, doc))
	}
	for _, c := range []struct {
		org, proj string
		egress    string
		allow     string
		agent     bool
	}{
		{"browser:\n  egress: allowlist\n  allow: [\"*.github.com\"]\n", "browser:\n  egress: open\n", "allowlist", "*.github.com", true},
		{"browser:\n  egress: off\n", "browser:\n  egress: allowlist\n  allow: [docs.example.com]\n", "off", "", true},
		{"", "browser:\n  egress: allowlist\n  allow: [docs.example.com]\n", "allowlist", "docs.example.com", true},
		// two allowlists: only what both allow, the narrower name kept
		{"browser:\n  egress: allowlist\n  allow: [\"*.github.com\", docs.example.com]\n",
			"browser:\n  egress: allowlist\n  allow: [api.github.com, evil.example, \"*.example.com\"]\n",
			"allowlist", "api.github.com,docs.example.com", true},
		{"browser:\n  agent_access: false\n", "browser:\n  agent_access: true\n", "open", "", false},
		{"browser:\n  agent_access: true\n", "browser:\n  agent_access: false\n", "open", "", false},
	} {
		r := Merge(load(c.org), load(c.proj)).BrowserRules()
		if r.Egress != c.egress || strings.Join(r.Allow, ",") != c.allow || r.AgentAccess != c.agent {
			t.Errorf("org %q project %q: %+v, want egress %s allow %q agent %v", c.org, c.proj, r, c.egress, c.allow, c.agent)
		}
	}
}
