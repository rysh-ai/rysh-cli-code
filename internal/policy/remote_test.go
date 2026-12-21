// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Design 119: the remote: section. Defaults: approval required, every scope
// allowed, routes relay + lan (r5: no tailscale), lan off.
func TestRemoteDefaults(t *testing.T) {
	r := Load(t.TempDir()).RemoteRules()
	if !r.RequireDeviceApproval || r.LAN || r.Reason != "" ||
		!reflect.DeepEqual(r.MaxScope, RemoteScopes) || !reflect.DeepEqual(r.Routes, []string{"relay", "lan"}) || r.LANAllowed() {
		t.Fatalf("defaults = %+v", r)
	}
	var nilPolicy *Policy
	if r := nilPolicy.RemoteRules(); !r.RequireDeviceApproval {
		t.Fatalf("nil policy = %+v, want approval required", r)
	}
}

func TestRemoteSectionParsesAndShows(t *testing.T) {
	p := Load(writeMemoryPolicy(t, "remote:\n  routes: [relay]\n  require_device_approval: false\n  max_scope: [view, control]\n  lan: true\n"))
	if p.Err != nil {
		t.Fatalf("Err = %v", p.Err)
	}
	r := p.RemoteRules()
	// PL-2: a project file cannot turn device approval off.
	if !r.RequireDeviceApproval || !r.LAN || !reflect.DeepEqual(r.Routes, []string{"relay"}) || !reflect.DeepEqual(r.MaxScope, []string{"view", "control"}) {
		t.Fatalf("rules = %+v", r)
	}
	if !strings.Contains(p.Summary(), "remote:") || !strings.Contains(p.Summary(), "max_scope=view,control") {
		t.Fatalf("##policy summary does not show remote:\n%s", p.Summary())
	}
}

func TestRemoteSectionFailsClosed(t *testing.T) {
	for name, doc := range map[string]string{
		"unknown route": "remote:\n  routes: [ssh]\n",
		"unknown scope": "remote:\n  max_scope: [root]\n",
		"unknown key":   "remote:\n  open: true\n",
		"not a map":     "remote: yes\n",
		// r5 dropped the tailscale route: a file still naming it fails closed.
		"tailscale": "remote:\n  routes: [relay, tailscale]\n",
	} {
		p := Load(writeMemoryPolicy(t, doc))
		if p.Err == nil {
			t.Errorf("%s: no error", name)
		}
		r := p.RemoteRules()
		if !r.RequireDeviceApproval || r.LAN || r.LANAllowed() || len(r.Routes) != 0 || !reflect.DeepEqual(r.MaxScope, []string{"view"}) || r.Reason == "" {
			t.Errorf("%s: broken policy gave %+v, want approval on, no routes, max_scope [view], a reason", name, r)
		}
	}
}

// Strictest wins: an org file requiring approval cannot be loosened by the
// project file; scopes and routes intersect; lan needs both.
func TestRemoteMergeStrictestWins(t *testing.T) {
	load := func(doc string) *Policy {
		if doc == "" {
			return Load(t.TempDir())
		}
		return Load(writeMemoryPolicy(t, doc))
	}
	org := load("remote:\n  require_device_approval: true\n  max_scope: [view, control, files]\n  routes: [relay, lan]\n  lan: false\n")
	proj := load("remote:\n  require_device_approval: false\n  max_scope: [control, files, admin]\n  routes: [lan]\n  lan: true\n")
	r := Merge(org, proj).RemoteRules()
	if !r.RequireDeviceApproval {
		t.Fatal("project file turned off the org's require_device_approval")
	}
	if !reflect.DeepEqual(r.MaxScope, []string{"control", "files"}) || !reflect.DeepEqual(r.Routes, []string{"lan"}) || r.LAN || r.LANAllowed() {
		t.Fatalf("merged = %+v", r)
	}
	// PL-2 (security-lead ledger 1133): require_device_approval: false binds
	// only from the org or user policy file; a project file may only turn
	// approval on, so a cloned repo cannot switch it off.
	if r := Merge(load(""), load("remote:\n  require_device_approval: false\n")).RemoteRules(); !r.RequireDeviceApproval {
		t.Fatalf("a project file turned device approval off: %+v", r)
	}
	if r := load("remote:\n  require_device_approval: false\n").RemoteRules(); !r.RequireDeviceApproval {
		t.Fatalf("a project file alone turned device approval off: %+v", r)
	}
	orgFile := filepath.Join(t.TempDir(), "org.yaml")
	if err := os.WriteFile(orgFile, []byte("remote:\n  require_device_approval: false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := Merge(LoadOrg(orgFile), load("")).RemoteRules(); r.RequireDeviceApproval {
		t.Fatalf("the org file's false did not turn device approval off: %+v", r)
	}
	if r := Merge(LoadOrg(orgFile), load("remote:\n  require_device_approval: true\n")).RemoteRules(); !r.RequireDeviceApproval {
		t.Fatalf("a project file could not turn approval back on: %+v", r)
	}
}

// Design 119 S2 (r5): the lan door opens only when lan: true in every file
// that has a remote: section AND lan is among the allowed routes.
func TestRemoteLANNeedsLanAndRoute(t *testing.T) {
	load := func(doc string) *Policy {
		if doc == "" {
			return Load(t.TempDir())
		}
		return Load(writeMemoryPolicy(t, doc))
	}
	for _, tc := range []struct {
		name     string
		org, prj string
		want     bool
	}{
		{"no remote section", "", "", false},
		{"project lan true, default routes", "", "remote:\n  lan: true\n", true},
		{"lan true but routes leave lan out", "", "remote:\n  lan: true\n  routes: [relay]\n", false},
		{"org routes leave lan out", "remote:\n  routes: [relay]\n", "remote:\n  lan: true\n", false},
		{"org section silent on lan", "remote:\n  max_scope: [view]\n", "remote:\n  lan: true\n", false},
		{"both say lan", "remote:\n  lan: true\n", "remote:\n  lan: true\n  routes: [lan]\n", true},
		{"org says no", "remote:\n  lan: false\n", "remote:\n  lan: true\n", false},
	} {
		var p *Policy
		if tc.org == "" {
			p = load(tc.prj)
		} else {
			orgFile := filepath.Join(t.TempDir(), "org.yaml")
			if err := os.WriteFile(orgFile, []byte(tc.org), 0o644); err != nil {
				t.Fatal(err)
			}
			p = Merge(LoadOrg(orgFile), load(tc.prj))
		}
		if got := p.RemoteRules().LANAllowed(); got != tc.want {
			t.Errorf("%s: LANAllowed = %v, want %v (%+v)", tc.name, got, tc.want, p.RemoteRules())
		}
	}
	if r := load("remote:\n  routes: [relay, tailscale]\n  lan: true\n").RemoteRules(); r.LANAllowed() {
		t.Fatalf("a broken policy allowed lan: %+v", r)
	}
}
