// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"

	"github.com/rysh-ai/rysh-cli-code/internal/tools"
)

// calendarEnv reads the hosted run's variables (the daemon's own environment).
var calendarEnv = os.LookupEnv

// assistantCalendarTool is the calendar tool of the owner's assistant on a hosted run (S4-D2 m3d, design 144 D13):
// only the assistant profile, and only when the run carries the calendar's two variables; nil (a nil interface)
// otherwise. Other humanoids never get it.
func assistantCalendarTool(assistant bool, lookup func(string) (string, bool)) tools.ToolExecutor {
	if !assistant {
		return nil
	}
	if t := tools.CalendarToolFromEnv(lookup); t != nil {
		return t
	}
	return nil // never a typed nil in the interface
}

// calendarEnvState says, by variable NAME only, why the assistant has or lacks the calendar tool (S4-D3): "on",
// or which of the two variables is missing or not a usable URL. Never a value: the daemon log carries it.
func calendarEnvState(lookup func(string) (string, bool)) string {
	tok, _ := lookup(tools.CalendarTokenEnv)
	base, _ := lookup(tools.CalendarBaseEnv)
	switch {
	case tok == "" && base == "":
		return "off: " + tools.CalendarTokenEnv + " and " + tools.CalendarBaseEnv + " missing"
	case tok == "":
		return "off: " + tools.CalendarTokenEnv + " missing"
	case base == "":
		return "off: " + tools.CalendarBaseEnv + " missing"
	case tools.CalendarToolFromEnv(lookup) == nil:
		return "off: " + tools.CalendarBaseEnv + " is not a usable URL"
	}
	return "on"
}
