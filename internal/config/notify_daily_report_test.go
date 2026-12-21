// SPDX-License-Identifier: Apache-2.0

package config

import (
	"strings"
	"testing"
	"time"
)

// MORNING-REPORT step 2: notify.daily_report turns the daily report on at a
// local hour; send also tells the needs_you sinks it is ready.
func TestNotifyDailyReportDefaultsOff(t *testing.T) {
	d := loadNotify(t, "ui:\n  shell: bash\n").NotifyDailyReport
	if d.Enabled() || d.Send {
		t.Fatalf("on with nothing set: %+v", d)
	}
}

func TestNotifyDailyReportLoads(t *testing.T) {
	c := loadNotify(t, `notify:
  needs_you:
    push: rysh
  daily_report:
    at: "07:30"
    send: true
`)
	d := c.NotifyDailyReport
	if !d.Enabled() || d.At != 7*time.Hour+30*time.Minute || !d.Send || len(d.Problems) != 0 {
		t.Fatalf("daily_report = %+v", d)
	}
	if c.NotifyNeedsYou.Push != "rysh" {
		t.Fatalf("needs_you lost beside daily_report: %+v", c.NotifyNeedsYou)
	}
	if m := loadNotify(t, "notify:\n  daily_report:\n    at: \"00:00\"\n").NotifyDailyReport; !m.Enabled() || m.At != 0 || m.Send {
		t.Fatalf("midnight = %+v", m)
	}
}

func TestNotifyDailyReportBadHourIsOff(t *testing.T) {
	for _, at := range []string{"25:00", "7am", "07:60", "7:5", "-1:00", "07:30:00"} {
		d := loadNotify(t, "notify:\n  daily_report:\n    at: \""+at+"\"\n    send: true\n").NotifyDailyReport
		if d.Enabled() {
			t.Fatalf("at %q turned it on: %+v", at, d)
		}
		if len(d.Problems) != 1 || !strings.Contains(d.Problems[0], "notify.daily_report.at") {
			t.Fatalf("at %q problems %v", at, d.Problems)
		}
	}
}
