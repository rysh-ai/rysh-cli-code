// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/courier"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// Reserved pane meta (security-lead ledger 335, PM-1). MsgPaneSetMeta and a
// pane's birth meta reach the pane over the session bus, and anyone holding
// the bus credential can publish there. metaKeyReserved is the one list of
// keys only the daemon's own command path may write; the pane applies such a
// write only against a grant that path registered in this process for that
// exact (pane, key, value) just before it sent the message. A bus client
// cannot write daemon memory, and a grant is spent on use, so a replayed
// message finds nothing.

// metaKeyReserved is the one list of reserved pane meta keys (ledger 335
// PM-2): `##pane meta`, the pane sink, birth meta and restore all ask it.
// PM-3d (design 101) adds the keys the daemon trusts to resume an agent: the
// claude/codex session ids (also validated at use, SP-1) and the usage-limit
// resume choice (W3-1). G3b (PM-1b) adds the approve status only ##review
// approve writes: review.pr_url and review.approve.*. BP adds the Boat link
// only ##boat move writes: boat.sandbox and boat.pane.
func metaKeyReserved(key string) string {
	switch key {
	case metaClaudeSessionID, metaCodexSessionID:
		return fmt.Sprintf("meta key %q is reserved: the daemon writes it when it starts or adopts an agent (##pane meta may set a valid id)", key)
	case domain.PaneMetaUsageLimitResume, domain.PaneMetaUsageLimitResumeText:
		return fmt.Sprintf("meta key %q is reserved: it is set only by ##limit resume", key)
	case domain.PaneMetaUsageLimitRotate, domain.PaneMetaUsageLimitRotateContext:
		// LIMIT-ROTATE (design 135): which agents a pane may move to is the
		// driver's choice; an agent must not widen its own list.
		return fmt.Sprintf("meta key %q is reserved: it is set only by ##limit rotate", key)
	case domain.PaneMetaUsageLimitRotatedFrom, domain.PaneMetaUsageLimitRotatedSID,
		domain.PaneMetaUsageLimitRotatedModel, domain.PaneMetaUsageLimitRotatedAt,
		domain.PaneMetaUsageLimitRotatedReset, domain.PaneMetaUsageLimitRotatedHead:
		// The session ##limit back resumes; a forged one would resume another.
		return fmt.Sprintf("meta key %q is reserved: the daemon writes it when it rotates the pane's agent", key)
	case boatMetaSandbox, boatMetaPane:
		// BP: the link to the pane's Boat run; an agent must not fake or cut it.
		return fmt.Sprintf("meta key %q is reserved: it is set only by ##boat move", key)
	case reviewMetaPRURL:
		return fmt.Sprintf("meta key %q is reserved: it is set only by ##review approve", key)
	case reviewMetaPR:
		// Design 139 r4 (MED-1): the reviewer mark; cleared, plan-first off would lift the gate.
		return fmt.Sprintf("meta key %q is reserved: it is set only by ##review pr", key)
	case metaPaneArchived:
		// ARCH: archived means hidden and not resumed; only the verb sets it.
		return fmt.Sprintf("meta key %q is reserved: it is set only by ##pane archive", key)
	case courier.MetaOpenCodeServer, courier.MetaOpenCodeSession:
		// N3-CX: where the courier steers this pane's messages; a pane must
		// not point it at another server or session.
		return fmt.Sprintf("meta key %q is reserved: it is set only by ##opencode", key)
	case courier.MetaCodexAppServer:
		// N3-CX Codex: the app-server socket the courier steers; same rule.
		return fmt.Sprintf("meta key %q is reserved: it is set only by ##codex --steerable", key)
	}
	if key == domain.PaneMetaUsageLimit || strings.HasPrefix(key, domain.PaneMetaUsageLimit+".") {
		// USAGE-BAR (security-lead 15459 LOW-2): the limit and the window
		// reading are the daemon's live view; nobody may fake or hide them.
		// The two resume keys are matched above and keep their own rule.
		return fmt.Sprintf("meta key %q is reserved: the daemon writes it from the screen and the CLI's own records", key)
	}
	if strings.HasPrefix(key, "meter.") {
		// SC-E6: the pane's live meter. An agent could otherwise hide its own
		// cost or context fill from the people watching it.
		return fmt.Sprintf("meta key %q is reserved: the usage ledger writes it", key)
	}
	if key == metaAgentParent {
		return fmt.Sprintf("meta key %q is reserved: the daemon writes it when an agent pane is started from another pane", key)
	}
	if key == metaAgentPlanFirst {
		return fmt.Sprintf("meta key %q is reserved: it is set only by ##pane plan-first", key)
	}
	if key == metaAgentPlanApproved {
		// E7-CORE: the agent the gate holds must not lift it.
		return fmt.Sprintf("meta key %q is reserved: it is set only by ##pane plan approve", key)
	}
	if key == metaAgentModePlan || key == metaAgentEffort || key == metaAgentModel {
		return fmt.Sprintf("meta key %q is reserved: it is set only by ##pane mode", key)
	}
	if strings.HasPrefix(key, "review.merge.") {
		// SC-C2: the merge progress, likewise the daemon's alone.
		return fmt.Sprintf("meta key %q is reserved: it is set only by the review panel's merge", key)
	}
	if strings.HasPrefix(key, "review.approve.") {
		// The reviewed agent could otherwise fake an approval, a PR link the
		// panel opens, or a "running" state that disables Approve.
		return fmt.Sprintf("meta key %q is reserved: it is set only by ##review approve", key)
	}
	return paneMetaReserved(key)
}

// ownerSettableReserved is a reserved key `##pane meta` may still write — the
// owner's own command path, granted — after its own check (a session id must
// be a valid one). Every other reserved key only its own command writes.
func ownerSettableReserved(key string) bool {
	return key == metaClaudeSessionID || key == metaCodexSessionID
}

// reservedMetaGrantTTL bounds an unused grant (a send that never arrived).
var reservedMetaGrantTTL = 30 * time.Second

type reservedMetaGrant struct{ pane, key, value string }

var reservedMetaGrants = struct {
	sync.Mutex
	m map[reservedMetaGrant][]time.Time
}{m: map[reservedMetaGrant][]time.Time{}}

// grantReservedPaneMeta lets the pane apply one MsgPaneSetMeta{key, value}
// for a reserved key. Call it right before the send.
func grantReservedPaneMeta(paneID, key, value string) {
	g := reservedMetaGrant{paneID, key, value}
	reservedMetaGrants.Lock()
	defer reservedMetaGrants.Unlock()
	reservedMetaGrants.m[g] = append(liveGrants(reservedMetaGrants.m[g], time.Now()), time.Now().Add(reservedMetaGrantTTL))
}

// takeReservedPaneMetaGrant spends a live grant for exactly this write.
func takeReservedPaneMetaGrant(paneID, key, value string) bool {
	g := reservedMetaGrant{paneID, key, value}
	reservedMetaGrants.Lock()
	defer reservedMetaGrants.Unlock()
	live := liveGrants(reservedMetaGrants.m[g], time.Now())
	if len(live) == 0 {
		delete(reservedMetaGrants.m, g)
		return false
	}
	if live = live[1:]; len(live) == 0 {
		delete(reservedMetaGrants.m, g)
	} else {
		reservedMetaGrants.m[g] = live
	}
	return true
}

func liveGrants(expiries []time.Time, now time.Time) []time.Time {
	out := expiries[:0]
	for _, e := range expiries {
		if now.Before(e) {
			out = append(out, e)
		}
	}
	return out
}

// sendPaneMetaAsDaemon is how the daemon's own command path writes pane meta:
// a reserved key is granted first, so the pane accepts it.
func sendPaneMetaAsDaemon(pub *msg.NATSPublisher, paneID, key, value string) error {
	if metaKeyReserved(key) != "" {
		grantReservedPaneMeta(paneID, key, value)
	}
	return pub.Send(msg.T("pane", paneID, "inbox"), &msg.MsgPaneSetMeta{Key: key, Value: value})
}
