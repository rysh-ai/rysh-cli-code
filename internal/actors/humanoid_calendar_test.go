// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/tools"
)

func TestAssistantCalendarToolOnlyForTheHostedAssistant(t *testing.T) {
	env := map[string]string{tools.CalendarTokenEnv: "RYSHPH-cal-0001", tools.CalendarBaseEnv: "http://10.0.0.1:7777/c/assistant_calendar_token"}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	none := func(string) (string, bool) { return "", false }
	got := assistantCalendarTool(true, lookup)
	if got == nil || got.Spec().Name != "calendar" {
		t.Fatalf("hosted assistant: %v, want the calendar tool", got)
	}
	if got := assistantCalendarTool(false, lookup); got != nil {
		t.Fatalf("another humanoid got %v", got)
	}
	if got := assistantCalendarTool(true, none); got != nil {
		t.Fatalf("no variables: %#v, want a nil interface (no typed nil)", got)
	}
}
