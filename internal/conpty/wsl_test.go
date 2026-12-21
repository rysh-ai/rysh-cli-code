// SPDX-License-Identifier: Apache-2.0

package conpty

import (
	"reflect"
	"testing"
)

// WSL-PANES: ui.shell "wsl" runs the pane in the default WSL distro, "wsl:<distro>" in that one; the agent the
// pane starts then runs inside WSL.
func TestResolveShellWSL(t *testing.T) {
	const wsl = `C:\Windows\System32\wsl.exe`
	found := map[string]string{"wsl.exe": wsl, "pwsh.exe": `C:\pwsh.exe`}
	noEnv := func(string) string { return "" }
	for _, tc := range []struct {
		configured string
		wantArgs   []string
		wantErr    bool
	}{
		{configured: "wsl"},
		{configured: "WSL"},
		{configured: wsl},
		{configured: "wsl:Ubuntu-22.04", wantArgs: []string{"-d", "Ubuntu-22.04"}},
		{configured: "wsl:rysh-wsl1", wantArgs: []string{"-d", "rysh-wsl1"}},
		{configured: "wsl:", wantErr: true},
		{configured: "wsl:two words", wantErr: true},
		{configured: "wsl:-u root", wantErr: true},
		{configured: "wsl:a;b", wantErr: true},
	} {
		t.Run(tc.configured, func(t *testing.T) {
			got, err := ResolveShell(tc.configured, true, noEnv, fakeLook(found))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ResolveShell(%q) = %+v, want an error (a distro is a plain name)", tc.configured, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolveShell(%q): %v", tc.configured, err)
			}
			if got.Path != wsl || !reflect.DeepEqual(got.Args, tc.wantArgs) {
				t.Fatalf("ResolveShell(%q) = %+v, want %s %q", tc.configured, got, wsl, tc.wantArgs)
			}
			// No prompt hook goes into WSL: OSC 7 from there would report a Linux path as the pane's cwd.
			hooked, env := ShellHook(got, true)
			if !reflect.DeepEqual(hooked.Args, tc.wantArgs) || len(env) != 0 {
				t.Fatalf("ShellHook(wsl) = %+v %q, want it untouched", hooked, env)
			}
		})
	}
	if _, err := ResolveShell("wsl", true, noEnv, fakeLook(map[string]string{"pwsh.exe": `C:\pwsh.exe`})); err == nil {
		t.Error("wsl configured but wsl.exe missing: want an error, not a silent PowerShell pane")
	}
}

func TestWSLEnv(t *testing.T) {
	for _, tc := range []struct {
		name     string
		existing string
		names    []string
		want     string
	}{
		{name: "fresh", names: []string{"TERM", "RYSH_PANE_ID"}, want: "WSLENV=TERM/u:RYSH_PANE_ID/u"},
		{name: "keeps the user's entries", existing: "GOPATH/p:FOO", names: []string{"TERM"}, want: "WSLENV=GOPATH/p:FOO:TERM/u"},
		{name: "no duplicate, any case", existing: "term/u", names: []string{"TERM", "COLORTERM"}, want: "WSLENV=term/u:COLORTERM/u"},
		{name: "never PATH or PWD", names: []string{"Path", "PWD", "TERM"}, want: "WSLENV=TERM/u"},
		{name: "nothing to add", existing: "", names: nil, want: ""},
		{name: "only plain names (5b62aedb LOW)", names: []string{"X:PATH/l", "A/p", "1X", "B-C", "", "TERM", "_OK1"}, want: "WSLENV=TERM/u:_OK1/u"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := WSLEnv(tc.existing, tc.names); got != tc.want {
				t.Fatalf("WSLEnv(%q, %q) = %q, want %q", tc.existing, tc.names, got, tc.want)
			}
		})
	}
}
