// SPDX-License-Identifier: Apache-2.0

package agentcli

import (
	"slices"
	"strings"
	"testing"
)

// T3-1b (c): Pi (pi), Muse Code (muse) and fx (fx) join the seven.

func TestAgentsAreTheTen(t *testing.T) {
	var kinds []string
	bins := map[string]string{}
	for _, a := range Agents() {
		kinds = append(kinds, a.Kind)
		bins[a.Kind] = a.Binary
	}
	want := []string{"claude", "codex", "opencode", "cursor", "grok", "kiro", "antigravity", "pi", "muse", "fx"}
	if !slices.Equal(kinds, want) {
		t.Fatalf("agents = %v, want %v", kinds, want)
	}
	if bins["pi"] != "pi" || bins["muse"] != "muse" || bins["fx"] != "fx" {
		t.Errorf("binaries = %v", bins)
	}
	for _, a := range Agents() {
		switch a.Kind {
		case "pi", "muse", "fx":
			if !strings.Contains(a.Proxy, "cannot govern") || !strings.Contains(a.Proxy, "strict mode refuses ##"+a.Kind) {
				t.Errorf("%s proxy line must say plainly it is not governed: %q", a.Kind, a.Proxy)
			}
		}
	}
}

func TestCheckPi(t *testing.T) {
	// pi auth check needs a provider; rysh does not guess one, and a provider
	// key in the shell is not Pi's login (pi keeps no key): Unknown, nothing run.
	f := &fake{paths: map[string]string{"pi": "/b/pi"}, env: map[string]string{"ANTHROPIC_API_KEY": "synthetic"}}
	r := f.check("pi")
	if r.Status != Unknown || r.Path != "/b/pi" || !strings.Contains(r.Detail, "/login") || strings.Contains(r.Detail, "synthetic") {
		t.Errorf("pi: %+v", r)
	}
	if len(f.calls) != 0 {
		t.Errorf("pi check ran a command: %v", f.calls)
	}
}

func TestCheckMuse(t *testing.T) {
	f := &fake{paths: map[string]string{"muse": "/b/muse"}}
	if r := f.check("muse"); r.Status != Unknown || !strings.Contains(r.Detail, "META_API_KEY") {
		t.Errorf("no key: %+v", r)
	}
	f.env = map[string]string{"META_API_KEY": "synthetic"}
	if r := f.check("muse"); r.Status != Ready || !strings.Contains(r.Detail, "META_API_KEY") || strings.Contains(r.Detail, "synthetic") {
		t.Errorf("key by name: %+v", r)
	}
	if len(f.calls) != 0 {
		t.Errorf("muse check ran a command: %v", f.calls)
	}
}

func TestCheckFx(t *testing.T) {
	// fx.sh: fx doctor checks credentials and exits 1 when a check fails. The
	// fx JSON viewer has the same binary name and fails on "doctor" too.
	f := &fake{paths: map[string]string{"fx": "/b/fx"}}
	if r := f.check("fx"); r.Status != Ready || !strings.Contains(r.Detail, "fx doctor") {
		t.Errorf("doctor ok: %+v", r)
	}
	f.fail = map[string]bool{"/b/fx doctor": true}
	f.out = map[string]string{"/b/fx doctor": "credential: private-detail"}
	if r := f.check("fx"); r.Status != Unknown || !strings.Contains(r.Detail, "fx.sh") || strings.Contains(r.Detail, "private-detail") {
		t.Errorf("doctor failed: %+v", r)
	}
	f.env = map[string]string{"AI_GATEWAY_API_KEY": "synthetic"}
	n := len(f.calls)
	if r := f.check("fx"); r.Status != Ready || !strings.Contains(r.Detail, "AI_GATEWAY_API_KEY") || strings.Contains(r.Detail, "synthetic") {
		t.Errorf("key by name: %+v", r)
	}
	if len(f.calls) != n {
		t.Error("with AI_GATEWAY_API_KEY set fx doctor still ran")
	}
	for _, c := range f.calls {
		if strings.Contains(c, "login") || strings.Contains(c, " ask") || strings.Contains(c, " acp") {
			t.Errorf("fx check ran %q", c)
		}
	}
}

func TestT3bAgentsNotInstalled(t *testing.T) {
	f := &fake{}
	for _, k := range []string{"pi", "muse", "fx"} {
		if r := f.check(k); r.Status != NotInstalled {
			t.Errorf("%s: %+v", k, r)
		}
	}
}
