// SPDX-License-Identifier: Apache-2.0

package config

import (
	"fmt"
	"strings"
	"time"
)

// NotifyDailyReportConfig is MORNING-REPORT's daily report (sprint 0.2.30):
// a digest of what the agents did, written to <rysh dir>/reports/daily-<date>.md
// once a day. It is opt-in.
//
//	notify:
//	  daily_report:
//	    at: "07:00"   # local time, HH:MM; unset = off
//	    send: true    # also tell the needs_you sinks it is ready (the push names no pane)
type NotifyDailyReportConfig struct {
	At   time.Duration // past local midnight
	Send bool
	// Problems are values that were ignored; the daemon logs them.
	Problems []string
	on       bool
}

// Enabled reports whether the daily report is on.
func (d NotifyDailyReportConfig) Enabled() bool { return d.on }

type ryshNotifyDailyReport struct {
	At   string `yaml:"at"`
	Send bool   `yaml:"send"`
}

func applyNotifyDailyReport(d *NotifyDailyReportConfig, f ryshNotifyDailyReport) {
	v := strings.TrimSpace(f.At)
	if v == "" {
		return
	}
	at, ok := parseClockHHMM(v)
	if !ok {
		d.Problems = append(d.Problems, fmt.Sprintf("notify.daily_report.at %q: want HH:MM (00:00 to 23:59); the daily report is off", v))
		return
	}
	d.At, d.Send, d.on = at, f.Send, true
}

// parseClockHHMM reads a two-digit HH:MM.
func parseClockHHMM(v string) (time.Duration, bool) {
	if len(v) != 5 || v[2] != ':' {
		return 0, false
	}
	num := func(s string) (int, bool) {
		if s[0] < '0' || s[0] > '9' || s[1] < '0' || s[1] > '9' {
			return 0, false
		}
		return int(s[0]-'0')*10 + int(s[1]-'0'), true
	}
	h, ok1 := num(v[:2])
	m, ok2 := num(v[3:])
	if !ok1 || !ok2 || h > 23 || m > 59 {
		return 0, false
	}
	return time.Duration(h)*time.Hour + time.Duration(m)*time.Minute, true
}
