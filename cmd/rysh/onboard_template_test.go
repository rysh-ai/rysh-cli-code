// SPDX-License-Identifier: Apache-2.0

package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// ONBOARD-2 (sprint 0.2.30 row E): `rysh onboard --template <name>` asks the
// session's daemon to open the template (##onboard template <name>); an
// unknown name is refused before anything is sent.
func TestOnboardTemplateFlag(t *testing.T) {
	var sent [][]string
	old := onboardExec
	onboardExec = func(_ config.Config, args []string) error { sent = append(sent, args); return nil }
	t.Cleanup(func() { onboardExec = old })

	if err := runOnboard(config.Config{}, "", []string{"--template", "rm -rf", "--no-validate"}, nil); err == nil ||
		!strings.Contains(err.Error(), "fix-a-bug") || len(sent) != 0 {
		t.Fatalf("unknown template: err %v, sent %v", err, sent)
	}
	if err := runOnboard(config.Config{}, "", []string{"--template", "fix-a-bug", "--no-validate"}, nil); err != nil {
		t.Fatalf("fix-a-bug: %v", err)
	}
	if len(sent) != 1 || !slices.Equal(sent[0], aliasExecArgs("onboard", []string{"onboard", "template", "fix-a-bug"})) {
		t.Fatalf("sent %v", sent)
	}
}
