// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// ASSIST-PASTE (founder 2026-12-14T14:18:56Z, ASSIST-VPS): a clean, valid key
// pasted at a hidden prompt failed three times as "cannot reach anthropic:
// net/http: invalid header field value for X-Api-Key", because bytes the
// terminal adds around a paste reached the key. Every secret prompt now:
//   P1 drops the bracketed-paste markers (ESC[200~ / ESC[201~) around a value;
//   P2 refuses any other hidden character (control, DEL, zero-width, BOM) with
//      "the pasted value has hidden characters", never the value, and asks again;
//   P3 the onboard wizard's key step does the same before any validation ping.

func pipedSecret(t *testing.T, input string) (string, string) {
	t.Helper()
	var got string
	printed := captureStdout(t, func() {
		got = readSecretInput(bufio.NewReader(strings.NewReader(input)), "API key")
	})
	return got, printed
}

func TestSecretPromptDropsBracketedPasteMarkers(t *testing.T) {
	got, _ := pipedSecret(t, "\x1b[200~sk-ant-PASTEDKEY\x1b[201~\n")
	if got != "sk-ant-PASTEDKEY" {
		t.Fatalf("bracketed paste: got %q, want the key alone", got)
	}
}

func TestSecretPromptRefusesHiddenCharactersAndAsksAgain(t *testing.T) {
	for name, bad := range map[string]string{
		"escape":     "sk-ant-\x1bHIDDEN",
		"half mark":  "\x1b[200sk-ant-HIDDEN",
		"nul":        "sk-ant-HID\x00DEN",
		"del":        "sk-ant-HIDDEN\x7f",
		"zero width": "sk-ant-HID\u200bDEN",
		"bom":        "\ufeffsk-ant-HIDDEN",
		"bad utf-8":  "sk-ant-HID\xffDEN",
		"nbsp":       "sk-ant-HID\u00a0DEN",
	} {
		got, printed := pipedSecret(t, bad+"\nsk-ant-SECONDTRY\n")
		if got != "sk-ant-SECONDTRY" {
			t.Errorf("%s: got %q, want the refused value dropped and the second line taken", name, got)
		}
		if !strings.Contains(printed, "hidden characters") {
			t.Errorf("%s: no hidden-characters message in %q", name, printed)
		}
		if strings.Contains(printed, "HIDDEN") {
			t.Errorf("%s: the message shows the value", name)
		}
	}
}

// S-1 (16503): the same prompt takes e-mail app passwords ("abcd efgh ijkl mnop")
// and one-line JSON credentials, so a plain interior space is kept.
func TestSecretPromptKeepsAnInteriorPlainSpace(t *testing.T) {
	if got, printed := pipedSecret(t, "abcd efgh ijkl mnop\n"); got != "abcd efgh ijkl mnop" || strings.Contains(printed, "hidden characters") {
		t.Fatalf("app password with spaces: got %q, printed %q", got, printed)
	}
}

func TestSecretPromptKeepsReferencesAndEmpty(t *testing.T) {
	if got, _ := pipedSecret(t, "${ANTHROPIC_API_KEY}\n"); got != "${ANTHROPIC_API_KEY}" {
		t.Errorf("reference: %q", got)
	}
	if got, _ := pipedSecret(t, "\n"); got != "" {
		t.Errorf("empty line: %q, want empty (the caller's reference default)", got)
	}
}

func TestOnboardKeyStepRefusesHiddenCharactersBeforeValidating(t *testing.T) {
	m := newOnboardModel(config.Config{}, "", false, "", "")
	m.provider = onboardProviders()[0]
	m.startTextStep(stepKey, "sk-ant-HID\u200bDEN", "")
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	om := next.(onboardModel)
	if om.step != stepValidateResult || !strings.Contains(om.valErr, "hidden characters") || cmd != nil {
		t.Fatalf("hidden character at the key step: step %v valErr %q cmd %v, want the result step with the message and no ping", om.step, om.valErr, cmd != nil)
	}
	if strings.Contains(om.valErr, "HIDDEN") || om.key.Literal != "" {
		t.Fatalf("the refused key reached the message or the model")
	}
}
