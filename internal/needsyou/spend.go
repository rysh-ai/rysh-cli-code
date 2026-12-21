// SPDX-License-Identifier: Apache-2.0

package needsyou

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// EventSpend is a spend alert: a pane's or a customer's spend today reached
// a level of its ceiling (SPEND-ALERT, msg.MsgUsageSpendAlert). Reason is
// ReasonSpend; Level and Scope say which level of which ceiling.
const (
	EventSpend  = "spend"
	ReasonSpend = "spend"
)

// PaneNames maps every pane in the layout (mirrors left out) to its name.
func PaneNames(tabs []domain.TabSnapshot) map[string]string {
	out := map[string]string{}
	for i := range tabs {
		if strings.HasPrefix(tabs[i].ID, mirrorPrefix) {
			continue
		}
		for p := range domain.PanesInTab(&tabs[i]) {
			out[p.ID] = paneName(p)
		}
	}
	return out
}

// tenantName is a tenant name a sink may show (proxy tenant ids are plain).
var tenantName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// spendAlert is the sinks' form of a ledger crossing, or false for one the
// ledger could not have sent (security-lead-rysh-code 15461 MED-1: any client
// on the session bus can publish on the subject): an unknown scope, a level
// that is not configured, a pane not in the last layout, or a day not today
// (UTC). A tenant name that is not plain characters is left out, as is any
// tenant on a pane scope.
func spendAlert(sa *msg.MsgUsageSpendAlert, names map[string]string, levels []int, now time.Time) (Alert, string, bool) {
	switch {
	case sa.Scope != msg.UsageScopePane && sa.Scope != msg.UsageScopePaneUSD && sa.Scope != msg.UsageScopeTenant:
		return Alert{}, "scope", false
	case sa.Level < 1 || sa.Level > 100 || !slices.Contains(levels, sa.Level):
		return Alert{}, "level", false
	case names[sa.PaneID] == "":
		return Alert{}, "pane", false
	case sa.Day != now.UTC().Format("2006-01-02"):
		return Alert{}, "day", false
	}
	tenant := ""
	if sa.Scope == msg.UsageScopeTenant && tenantName.MatchString(sa.Tenant) {
		tenant = sa.Tenant
	}
	return Alert{Event: EventSpend, Reason: ReasonSpend, PaneID: sa.PaneID, PaneName: names[sa.PaneID],
		Level: sa.Level, Scope: sa.Scope, Tenant: tenant}, "", true
}

// spendText is a spend alert's line: names and numbers only.
func (a Alert) spendText() string {
	pct := strconv.Itoa(a.Level) + "%"
	switch a.Scope {
	case msg.UsageScopePaneUSD:
		return "rysh: " + a.PaneName + " reached " + pct + " of its daily cost budget"
	case msg.UsageScopeTenant:
		who := "a customer"
		if a.Tenant != "" {
			who = "customer " + a.Tenant
		}
		return "rysh: " + who + " reached " + pct + " of its daily token budget (pane " + a.PaneName + ")"
	}
	return "rysh: " + a.PaneName + " reached " + pct + " of its daily token budget"
}
