// SPDX-License-Identifier: Apache-2.0

package tui

// usage_bar.go — USAGE-BAR (design 129): the pane border title's usage
// segment, from live meta: a limit hit ("limit ↻15:45") or a window reading
// ("5h 62% ↻14:30"); nothing when there is neither. A hit wins over a
// reading. Only whole numbers and an allow-listed label are ever shown.

import (
	"regexp"
	"strconv"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

var (
	usagePctOK   = regexp.MustCompile(`^[0-9]{1,3}$`)
	usageLabelOK = regexp.MustCompile(`^[0-9a-z]{1,4}$`) // security-lead 15459 LOW-1
)

// paneUsageLabel is the usage segment for a pane's meta, or "".
func paneUsageLabel(meta map[string]string, now time.Time, loc *time.Location) string {
	if loc == nil {
		loc = time.Local
	}
	if meta[domain.PaneMetaUsageLimit] != "" {
		if at, ok := usageMillis(meta[domain.PaneMetaUsageLimitReset], now); ok {
			return "limit ↻" + usageResetText(at, now, loc)
		}
		return "limit"
	}
	pct, label := meta[domain.PaneMetaUsageWindowPct], meta[domain.PaneMetaUsageWindow]
	if !usagePctOK.MatchString(pct) || !usageLabelOK.MatchString(label) {
		return ""
	}
	if n, err := strconv.Atoi(pct); err != nil || n > 100 {
		return ""
	}
	at, ok := usageMillis(meta[domain.PaneMetaUsageWindowReset], now)
	if !ok {
		return ""
	}
	return label + " " + pct + "% ↻" + usageResetText(at, now, loc)
}

// usageMillis reads unix millis that are still ahead of now.
func usageMillis(s string, now time.Time) (time.Time, bool) {
	ms, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	at := time.UnixMilli(ms)
	return at, at.After(now)
}

// usageResetText is the reset's clock time, with the weekday when it is more
// than a day out.
func usageResetText(at, now time.Time, loc *time.Location) string {
	if at.Sub(now) > 24*time.Hour {
		return at.In(loc).Format("Mon 15:04")
	}
	return at.In(loc).Format("15:04")
}
