// SPDX-License-Identifier: Apache-2.0

package main

import (
	"reflect"
	"testing"
)

// PROMPT-LIB (root design 150): rysh prompts is ##prompts through rysh exec.
func TestPromptsAliasExecArgs(t *testing.T) {
	for _, tc := range []struct {
		in   []string
		want []string
	}{
		{[]string{"prompts"}, []string{"exec", "--", "##prompts list"}},
		{[]string{"prompts", "use", "review@1", "pr=12"}, []string{"exec", "--", "##prompts use review@1 pr=12"}},
		{[]string{"prompts", "--session", "s1", "show", "review"}, []string{"exec", "--session", "s1", "--", "##prompts show review"}},
		{[]string{"prompts", "--json", "list"}, []string{"exec", "--json", "--", "##prompts list"}},
	} {
		if got := promptsExecArgs(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("promptsExecArgs(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if !ptylessCommands["prompts"] {
		t.Error("prompts talks to a running daemon and must not require a PTY")
	}
	if !ryshCmdNames["prompts"] {
		t.Error("rysh --prompts is missing: ##prompts is not in the ## table")
	}
}
