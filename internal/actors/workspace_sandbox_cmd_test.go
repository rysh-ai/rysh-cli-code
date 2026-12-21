// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"reflect"
	"strings"
	"testing"
)

// RN-5 / SEP-4 (founder 2026-12-15): ##sandbox is the command; ##boat and
// ##hosted stay full working aliases with no deprecation text. `move` goes to
// the boat handler, everything else to the hosted handler, args unchanged.

func TestSandboxCommandAliases(t *testing.T) {
	s, ok := lookupRyshCommand("sandbox")
	if !ok {
		t.Fatal("##sandbox is not a command")
	}
	if s.name != "sandbox" {
		t.Errorf("##sandbox resolves to %q", s.name)
	}
	for _, alias := range []string{"boat", "hosted"} {
		c, ok := lookupRyshCommand(alias)
		if !ok || c != s {
			t.Errorf("##%s does not resolve to the ##sandbox entry (ok=%v)", alias, ok)
		}
	}
	if !reflect.DeepEqual(s.aliases, []string{"boat", "hosted"}) {
		t.Errorf("##sandbox aliases = %v, want [boat hosted]", s.aliases)
	}
}

// RN-5 note d1812ddc (a)/(b), plus what ##boat does today: the boat-only subs
// move and back reach the boat handler under every name, and so do a bare
// ##boat (its usage text) and ##boat attach <sandbox>; everything else, under
// every name, reaches the hosted handler (attach [run-id] under ##sandbox and
// ##hosted, list under ##boat).
func TestSandboxCommandRoute(t *testing.T) {
	for _, c := range []struct {
		word string
		args []string
		want string
	}{
		{"sandbox", []string{"move"}, "boat"},
		{"sandbox", []string{"move", "p1", "--yes"}, "boat"},
		{"sandbox", []string{"back", "p1"}, "boat"},
		{"sandbox", nil, "hosted"},
		{"sandbox", []string{}, "hosted"},
		{"sandbox", []string{"list"}, "hosted"},
		{"sandbox", []string{"up", "--llm", "anthropic"}, "hosted"},
		{"sandbox", []string{"--llm", "anthropic"}, "hosted"},
		{"sandbox", []string{"attach", "r1"}, "hosted"},
		{"sandbox", []string{"stop"}, "hosted"},
		{"sandbox", []string{"status"}, "hosted"},
		{"sandbox", []string{"Move"}, "hosted"},
		{"boat", []string{"move"}, "boat"},
		{"boat", []string{"move", "--fleet", "t1"}, "boat"},
		{"boat", []string{"attach", "sb1"}, "boat"},
		{"boat", []string{"back"}, "boat"},
		{"boat", nil, "boat"},
		{"boat", []string{}, "boat"},
		{"boat", []string{"list"}, "hosted"},
		{"boat", []string{"status"}, "hosted"},
		{"hosted", nil, "hosted"},
		{"hosted", []string{"attach", "r1"}, "hosted"},
		{"hosted", []string{"list"}, "hosted"},
		{"hosted", []string{"move"}, "boat"},
		{"hosted", []string{"back", "p1"}, "boat"},
	} {
		if got := sandboxCommandRoute(c.word, c.args); got != c.want {
			t.Errorf("route(##%s %q) = %q, want %q", c.word, c.args, got, c.want)
		}
	}
}

func TestSandboxCommandHelp(t *testing.T) {
	s, ok := lookupRyshCommand("sandbox")
	if !ok {
		t.Fatal("##sandbox is not a command")
	}
	help := strings.Join(s.help, "")
	for _, want := range []string{"aliases ##boat, ##hosted", "##sandbox move", "##sandbox back", "##sandbox list", "##sandbox attach", "##sandbox stop"} {
		if !strings.Contains(help, want) {
			t.Errorf("##sandbox help lacks %q:\n%s", want, help)
		}
	}
	for _, line := range s.help {
		if !strings.HasPrefix(line, "  ##sandbox") {
			t.Errorf("help line does not start with ##sandbox: %q", line)
		}
	}
	low := strings.ToLower(help)
	for _, banned := range []string{"deprecated", "renamed", "old name"} {
		if strings.Contains(low, banned) {
			t.Errorf("##sandbox help says %q: the aliases are full commands", banned)
		}
	}
	for i := range ryshCommands {
		if n := ryshCommands[i].name; n == "boat" || n == "hosted" {
			t.Errorf("a separate ##%s entry is still in the table", n)
		}
	}
}
