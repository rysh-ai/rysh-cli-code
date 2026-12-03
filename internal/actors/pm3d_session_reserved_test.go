// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// PM-3d (design 101, security-lead note c): the keys the daemon trusts to
// resume an agent — the claude/codex session ids (validated at use, SP-1) and
// the usage-limit resume choice (W3-1) — are reserved at the pane sink like
// the PM-1 keys, so one rule covers every key the daemon trusts. Unlike the
// PM-1 keys, a VALID session id is still restored from a file: that is what
// brings a pane's claude back after a restart (session-persist).

var pm3dSessionKeys = []string{metaClaudeSessionID, metaCodexSessionID}

const pm3dValidSession = "11111111-2222-3333-4444-555555555555"

func TestPM3dSessionAndLimitKeysAreReservedAtTheSink(t *testing.T) {
	keys := append(append([]string{}, pm3dSessionKeys...), domain.PaneMetaUsageLimitResume, domain.PaneMetaUsageLimitResumeText)
	for _, k := range keys {
		if metaKeyReserved(k) == "" {
			t.Errorf("%s is not reserved", k)
		}
		got := sinkMeta(t, &PaneActor{id: "pm3d-" + k}, &msg.MsgPaneSetMeta{Key: k, Value: pm3dValidSession})
		if _, ok := got[k]; ok {
			t.Errorf("the pane applied %s from the bus without a grant", k)
		}
		grantReservedPaneMeta("pm3d-g-"+k, k, pm3dValidSession)
		got = sinkMeta(t, &PaneActor{id: "pm3d-g-" + k}, &msg.MsgPaneSetMeta{Key: k, Value: pm3dValidSession})
		if got[k] != pm3dValidSession {
			t.Errorf("a granted %s write was refused", k)
		}
	}
}

func TestPM3dRestoreKeepsOnlyValidSessionIDs(t *testing.T) {
	for _, k := range pm3dSessionKeys {
		if ok, why := restorableMeta(k, pm3dValidSession); !ok {
			t.Errorf("a valid %s is not restored (%s): a restart would lose the pane's agent", k, why)
		}
		if ok, _ := restorableMeta(k, "x; touch /tmp/pwned"); ok {
			t.Errorf("an invalid %s is restored", k)
		}
	}
	for _, k := range []string{domain.PaneMetaUsageLimitResume, domain.PaneMetaUsageLimitResumeText} {
		if ok, why := restorableMeta(k, "on"); ok || !strings.Contains(why, "never by a file") {
			t.Errorf("%s restorable from a file (ok=%v, %q)", k, ok, why)
		}
	}
	m := &sessionManifest{Tabs: []manifestTab{{Lanes: []manifestLane{{Stacks: []manifestStack{{Panes: []manifestPane{
		{ID: "pa", Meta: map[string]string{metaClaudeSessionID: pm3dValidSession, domain.PaneMetaUsageLimitResume: "on", "task": "keep"}},
	}}}}}}}}
	plan := planRestore(m, map[string]restoreLivePane{"pa": {}}, func(string, string) bool { return false }, func(string) bool { return false }, false)
	if plan.meta["pa"][metaClaudeSessionID] != pm3dValidSession || plan.meta["pa"]["task"] != "keep" {
		t.Errorf("restore plan lost the session id or a free key: %v", plan.meta)
	}
	if _, ok := plan.meta["pa"][domain.PaneMetaUsageLimitResume]; ok {
		t.Error("restore plan writes usage_limit.resume")
	}
}
