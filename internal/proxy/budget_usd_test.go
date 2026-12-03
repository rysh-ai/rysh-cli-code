// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

func TestBudgetMessageNamesTheUSDCeiling(t *testing.T) {
	m := budgetMessage(msg.MsgUsageCheckReply{PaneID: "p", Scope: msg.UsageScopePaneUSD, SpentMicroUSD: 5_100_000, CeilingMicroUSD: 5_000_000})
	for _, want := range []string{"estimated", "$5.10", "$5.00", "##cost budget $", "estimate"} {
		if !strings.Contains(m, want) {
			t.Errorf("message lacks %q: %s", want, m)
		}
	}
	if strings.Contains(m, "tokens used") {
		t.Errorf("a USD refusal talks about tokens: %s", m)
	}
}
