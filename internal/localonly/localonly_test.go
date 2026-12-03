// SPDX-License-Identifier: Apache-2.0

package localonly

import (
	"strings"
	"testing"
)

func TestCheckOffByDefault(t *testing.T) {
	t.Setenv(EnvVar, "")
	Set(false)
	if Enabled() {
		t.Fatal("local-only is on by default")
	}
	if err := Check("activation"); err != nil {
		t.Fatalf("Check with local-only off: %v", err)
	}
}

func TestCheckRefusesWhenOn(t *testing.T) {
	for _, on := range []func(*testing.T){
		func(t *testing.T) { t.Setenv(EnvVar, "1"); Set(false) },
		func(t *testing.T) { t.Setenv(EnvVar, ""); Set(true); t.Cleanup(func() { Set(false) }) },
	} {
		on(t)
		err := Check("upstream")
		if err == nil || !strings.Contains(err.Error(), "local-only mode is on") || !strings.Contains(err.Error(), "upstream") {
			t.Errorf("Check = %v", err)
		}
	}
	t.Setenv(EnvVar, "0")
	Set(false)
	if Enabled() {
		t.Error(`RYSH_LOCAL_ONLY=0 turned local-only on`)
	}
}

func TestPathsListEveryRyshServerPath(t *testing.T) {
	names := map[string]bool{}
	for _, p := range Paths {
		names[p.Name] = true
		if p.What == "" {
			t.Errorf("path %q has no description", p.Name)
		}
	}
	for _, want := range []string{"activation", "upstream", "registry", "phone-push", "sandboxes", "company", "family", "limits", "gateway", "team-approvals", "peer"} {
		if !names[want] {
			t.Errorf("Paths lacks %q", want)
		}
	}
}
