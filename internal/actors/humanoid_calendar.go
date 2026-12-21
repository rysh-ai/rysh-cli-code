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
