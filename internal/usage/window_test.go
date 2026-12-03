// SPDX-License-Identifier: Apache-2.0

package usage

import "testing"

func TestContextWindow(t *testing.T) {
	for model, want := range map[string]int64{
		"claude-opus-5-5":   200_000,
		"claude-sonnet-4-6": 200_000,
		"claude-haiku-5-5":  200_000,
		"gpt-4o":            128_000,
		"gpt-4o-mini":       128_000,
	} {
		if got, ok := ContextWindow(model); !ok || got != want {
			t.Errorf("ContextWindow(%q) = %d, %v; want %d", model, got, ok, want)
		}
	}
	for _, model := range []string{"", "some-new-model", "gpt-5"} {
		if got, ok := ContextWindow(model); ok {
			t.Errorf("ContextWindow(%q) = %d: an unknown model must not get a guessed window", model, got)
		}
	}
}
