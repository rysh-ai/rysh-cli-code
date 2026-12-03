// SPDX-License-Identifier: Apache-2.0

package agentic

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/memory"
)

func TestAppendRoleMemory(t *testing.T) {
	st, err := memory.OpenRole(t.TempDir(), "ops")
	if err != nil {
		t.Fatal(err)
	}
	if got := AppendRoleMemory("You are ops.", st, nil); got != "You are ops." {
		t.Errorf("empty memory changed the prompt: %q", got)
	}
	if _, err := st.Add(memory.KindFact, "Invoices go out on the 1st.", "ops", nil); err != nil {
		t.Fatal(err)
	}
	got := AppendRoleMemory("You are ops.", st, nil)
	if !strings.HasPrefix(got, "You are ops.") || !strings.Contains(got, "Invoices go out on the 1st.") {
		t.Errorf("prompt = %q", got)
	}
	if AppendRoleMemory("p", nil, nil) != "p" {
		t.Error("a nil store changed the prompt")
	}
}
