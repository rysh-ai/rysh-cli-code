// SPDX-License-Identifier: Apache-2.0

package agentcli

import (
	"slices"
	"strings"
	"testing"
)

// T3-1: Grok Build (grok), Kiro (kiro-cli) and Antigravity (agy) join the four.

func TestAgentsStartWithTheSeven(t *testing.T) {
	var kinds []string
	for _, a := range Agents() {
		kinds = append(kinds, a.Kind)
	}
	want := []string{"claude", "codex", "opencode", "cursor", "grok", "kiro", "antigravity"}
	if len(kinds) > len(want) {
		kinds = kinds[:len(want)] // T3-1b (c) adds pi, muse, fx after them
	}
	if !slices.Equal(kinds, want) {
		t.Fatalf("agents = %v, want %v", kinds, want)
	}
	bins := map[string]string{}
	for _, a := range Agents() {
		bins[a.Kind] = a.Binary
	}
	if bins["grok"] != "grok" || bins["kiro"] != "kiro-cli" || bins["antigravity"] != "agy" {
		t.Errorf("binaries = %v", bins)
	}
}

func TestCheckGrok(t *testing.T) {
	f := &fake{paths: map[string]string{"grok": "/b/grok"}}
	// grok documents no login-status command: without a key it is Unknown,
	// never Ready, and nothing is run (no session, no login).
	r := f.check("grok")
	if r.Status != Unknown || !strings.Contains(r.Detail, "grok login") {
		t.Errorf("no key: %+v", r)
	}
	f.env = map[string]string{"XAI_API_KEY": "synthetic"}
	r = f.check("grok")
	if r.Status != Ready || !strings.Contains(r.Detail, "XAI_API_KEY") || strings.Contains(r.Detail, "synthetic") {
		t.Errorf("key by name: %+v", r)
	}
	if len(f.calls) != 0 {
		t.Errorf("grok check ran a command: %v", f.calls)
	}
}

func TestCheckKiro(t *testing.T) {
	f := &fake{paths: map[string]string{"kiro-cli": "/b/kiro-cli", "kiro": "/b/kiro"},
		out: map[string]string{"/b/kiro-cli whoami": "Logged in with Builder ID\nProfile: someone-private"}}
	r := f.check("kiro")
	if r.Status != Ready || r.Path != "/b/kiro-cli" || strings.Contains(r.Detail, "someone-private") {
		t.Errorf("logged in: %+v", r)
	}
	f.out["/b/kiro-cli whoami"] = "Not logged in"
	f.fail = map[string]bool{"/b/kiro-cli whoami": true}
	if r := f.check("kiro"); r.Status != NotLoggedIn || !strings.Contains(r.Detail, "kiro-cli login") {
		t.Errorf("logged out: %+v", r)
	}
	f.out["/b/kiro-cli whoami"] = ""
	if r := f.check("kiro"); r.Status != NotLoggedIn {
		t.Errorf("failed whoami: %+v", r)
	}
	f.fail = nil
	f.out["/b/kiro-cli whoami"] = "something new"
	if r := f.check("kiro"); r.Status != Unknown {
		t.Errorf("unknown wording must not read as ready: %+v", r)
	}
	f.env = map[string]string{"KIRO_API_KEY": "synthetic"}
	n := len(f.calls)
	if r := f.check("kiro"); r.Status != Ready || !strings.Contains(r.Detail, "KIRO_API_KEY") || strings.Contains(r.Detail, "synthetic") {
		t.Errorf("key by name: %+v", r)
	}
	if len(f.calls) != n {
		t.Error("with KIRO_API_KEY set the whoami command still ran")
	}
	// "kiro" on PATH launches Kiro IDE by default: never taken for kiro-cli.
	g := &fake{paths: map[string]string{"kiro": "/b/kiro"}}
	if r := g.check("kiro"); r.Status != NotInstalled {
		t.Errorf("kiro IDE launcher: %+v", r)
	}
}

func TestCheckAntigravity(t *testing.T) {
	f := &fake{paths: map[string]string{"agy": "/b/agy"}}
	r := f.check("antigravity")
	if r.Status != Unknown || r.Path != "/b/agy" {
		t.Errorf("installed: %+v", r)
	}
	// GEMINI_API_KEY alone has no effect on agy (antigravity.google/docs/install):
	// it must not read as Ready.
	f.env = map[string]string{"GEMINI_API_KEY": "synthetic"}
	if r := f.check("antigravity"); r.Status == Ready || strings.Contains(r.Detail, "synthetic") {
		t.Errorf("a key alone read as ready: %+v", r)
	}
	if len(f.calls) != 0 {
		t.Errorf("antigravity check ran a command: %v", f.calls)
	}
}

func TestNewAgentsNotInstalledAndProxyLines(t *testing.T) {
	f := &fake{}
	for _, k := range []string{"grok", "kiro", "antigravity"} {
		if r := f.check(k); r.Status != NotInstalled {
			t.Errorf("%s: %+v", k, r)
		}
	}
	for _, a := range Agents() {
		switch a.Kind {
		case "grok":
			// T3-1 (a): governed with the grok adapter, and a login escapes it.
			if !strings.Contains(a.Proxy, "governed with the grok adapter") || !strings.Contains(a.Proxy, "GROK_HOME") || !strings.Contains(a.Proxy, "grok login") {
				t.Errorf("grok proxy line: %q", a.Proxy)
			}
		case "kiro":
			if !strings.Contains(a.Proxy, "cannot govern") {
				t.Errorf("%s proxy line must say plainly it is not governed: %q", a.Kind, a.Proxy)
			}
		case "antigravity":
			if !strings.Contains(a.Proxy, "not governed") {
				t.Errorf("antigravity proxy line: %q", a.Proxy)
			}
		}
	}
}
