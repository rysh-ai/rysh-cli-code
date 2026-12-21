// SPDX-License-Identifier: Apache-2.0

package needsyou

import (
	"strconv"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// HealthSamplesFromTabs lists the agent panes of a layout snapshot that carry
// health keys, skipping mirror tabs (a remote pane is watched by the daemon it
// runs on). Only flags, times, hashes and the given name are read; never the
// title, which can be a command line.
func HealthSamplesFromTabs(tabs []domain.TabSnapshot) []HealthSample {
	var out []HealthSample
	for i := range tabs {
		if strings.HasPrefix(tabs[i].ID, mirrorPrefix) {
			continue
		}
		for p := range domain.PanesInTab(&tabs[i]) {
			last, err := strconv.ParseInt(p.Meta[domain.PaneMetaHealthLast], 10, 64)
			if err != nil || last <= 0 {
				continue
			}
			s := HealthSample{
				ID:           p.ID,
				Name:         paneName(p),
				TurnOpen:     p.Meta[domain.PaneMetaHealthTurn] == "open",
				OutputAt:     time.UnixMilli(last).UTC(),
				Waiting:      p.Meta[domain.PaneMetaWaitSign],
				UsageLimited: p.Meta[domain.PaneMetaUsageLimit] != "",
			}
			if c := p.Meta[domain.PaneMetaHealthCalls]; c != "" {
				s.ToolCalls = strings.Split(c, ",")
			}
			out = append(out, s)
		}
	}
	return out
}
