// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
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

func TestCalendarEnvStateNamesOnlyTheVariable(t *testing.T) {
	const tok, base = "RYSHPH-cal-secret-0001", "http://10.0.0.1:7777/c/assistant_calendar_token"
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"both", map[string]string{tools.CalendarTokenEnv: tok, tools.CalendarBaseEnv: base}, "on"},
		{"none", map[string]string{}, "off: " + tools.CalendarTokenEnv + " and " + tools.CalendarBaseEnv + " missing"},
		{"no token", map[string]string{tools.CalendarBaseEnv: base}, "off: " + tools.CalendarTokenEnv + " missing"},
		{"empty token", map[string]string{tools.CalendarTokenEnv: "", tools.CalendarBaseEnv: base}, "off: " + tools.CalendarTokenEnv + " missing"},
		{"no base", map[string]string{tools.CalendarTokenEnv: tok}, "off: " + tools.CalendarBaseEnv + " missing"},
		{"bad base", map[string]string{tools.CalendarTokenEnv: tok, tools.CalendarBaseEnv: "ftp://" + tok}, "off: " + tools.CalendarBaseEnv + " is not a usable URL"},
	}
	for _, c := range cases {
		lookup := func(k string) (string, bool) { v, ok := c.env[k]; return v, ok }
		got := calendarEnvState(lookup)
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		if strings.Contains(got, tok) || strings.Contains(got, "10.0.0.1") {
			t.Errorf("%s: the state carries a value: %q", c.name, got)
		}
		if (got == "on") != (assistantCalendarTool(true, lookup) != nil) {
			t.Errorf("%s: state %q disagrees with the tool", c.name, got)
		}
	}
}
