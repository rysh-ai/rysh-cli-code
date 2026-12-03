// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strconv"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/usage"
	"github.com/rysh-ai/rysh-cli-code/internal/usagehist"
)

const usageHistoryUsage = "usage: rysh usage history [--days 7|30|90 | --hours 24] [--by model|workspace|day] [--json] [--csv PATH]\n       rysh usage limits [--json]"

// runUsageHistory is `rysh usage history …` (design 096 H-4): this machine's
// own harness usage records, by model, workspace or day. base says where to
// read; the flags set the window and the view. `rysh usage limits` (T3-6)
// shows the newest subscription window readings the harnesses recorded.
func runUsageHistory(args []string, base usagehist.Options, w io.Writer) error {
	if len(args) >= 2 && args[1] == "limits" {
		return runUsageLimits(args[2:], base, w)
	}
	if len(args) < 2 || args[1] != "history" {
		return errors.New(usageHistoryUsage)
	}
	days, hours, by, asJSON, csvPath := 30, 0, "model", false, ""
	daysSet := false
	rest := args[2:]
	for i := 0; i < len(rest); i++ {
		switch a := rest[i]; a {
		case "--json":
			asJSON = true
		case "--days", "--hours", "--by", "--csv":
			if i+1 >= len(rest) {
				return fmt.Errorf("rysh usage history: %s needs a value\n%s", a, usageHistoryUsage)
			}
			i++
			v := rest[i]
			switch a {
			case "--days":
				n, err := strconv.Atoi(v)
				if err != nil || (n != 7 && n != 30 && n != 90) {
					return fmt.Errorf("rysh usage history: --days is 7, 30 or 90, not %q", v)
				}
				days, daysSet = n, true
			case "--hours":
				if v != "24" {
					return fmt.Errorf("rysh usage history: --hours is 24, not %q", v)
				}
				hours = 24
			case "--by":
				if v != "model" && v != "workspace" && v != "day" {
					return fmt.Errorf("rysh usage history: --by is model, workspace or day, not %q", v)
				}
				by = v
			case "--csv":
				csvPath = v
			}
		default:
			return fmt.Errorf("rysh usage history: unknown argument %s\n%s", a, usageHistoryUsage)
		}
	}
	if hours > 0 && daysSet {
		return fmt.Errorf("rysh usage history: --hours and --days are two windows; name one\n%s", usageHistoryUsage)
	}
	base.Days, base.Hours = days, hours
	scan, err := usagehist.Read(base)
	if err != nil {
		return err
	}
	if csvPath != "" {
		if err := usagehist.WriteCSVFile(csvPath, scan.Rows); err != nil {
			if errors.Is(err, fs.ErrExist) {
				return fmt.Errorf("rysh usage history: %s exists; it is never overwritten, so name a new file", csvPath)
			}
			return err
		}
		fmt.Fprintf(w, "wrote %d rows (%s to %s) to %s\n", len(scan.Rows), scan.From, scan.To, csvPath)
		return nil
	}
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(scan)
	}
	return usagehist.WriteTable(w, scan, by)
}

func runUsageLimits(args []string, base usagehist.Options, w io.Writer) error {
	asJSON := false
	for _, a := range args {
		if a != "--json" {
			return fmt.Errorf("rysh usage limits: unknown argument %s\n%s", a, usageHistoryUsage)
		}
		asJSON = true
	}
	base.Days = 7 // a reading older than a week has long reset
	scan, err := usagehist.Read(base)
	if err != nil {
		return err
	}
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(scan.Limits)
	}
	now := base.Now
	if now.IsZero() {
		now = time.Now()
	}
	return usagehist.WriteLimits(w, scan, now)
}

// applyUsagePricing installs the config's usage.pricing (custom prices per
// model) for this process, as the session does at start.
func applyUsagePricing(m map[string]config.UsagePriceOverride) {
	if len(m) == 0 {
		return
	}
	ov := make(map[string]usage.Price, len(m))
	for k, v := range m {
		ov[k] = usage.Price{In: v.In, Out: v.Out, CacheRead: v.CacheRead, CacheWrite: v.CacheWrite}
	}
	usage.SetOverrides(ov)
}
