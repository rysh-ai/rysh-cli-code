// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

func followTab(ids ...string) *mirrorTab {
	var panes []domain.PaneSnapshot
	for _, id := range ids {
		panes = append(panes, domain.PaneSnapshot{ID: id})
	}
	return &mirrorTab{shareID: "s1", snap: domain.TabSnapshot{Lanes: []domain.LaneSnapshot{{ID: "l1",
		PaneGroups: []domain.PaneGroupSnapshot{{ID: "g1", ActivePaneID: ids[0], Panes: panes}}}}}, focusedPaneID: ids[0]}
}

// SC-C4 part C (C3): a viewer who follows moves its own view to the sharer's
// focus; only to a pane of the mirror; never when not following.
func TestApplyFollowFocus(t *testing.T) {
	mt := followTab("p1", "p2")
	if applyFollowFocus(mt, "p2") || mt.focusedPaneID != "p1" {
		t.Fatalf("moved while not following: %q", mt.focusedPaneID)
	}
	mt.following = true
	if !applyFollowFocus(mt, "p2") || mt.focusedPaneID != "p2" {
		t.Fatalf("following did not move the view: %q", mt.focusedPaneID)
	}
	if applyFollowFocus(mt, "not-in-the-mirror") || mt.focusedPaneID != "p2" {
		t.Fatalf("moved to a pane outside the mirror: %q", mt.focusedPaneID)
	}
	if applyFollowFocus(mt, "p2") {
		t.Error("an unchanged focus reported a move")
	}
}

// The watch heartbeat says the viewer is the CLI and whether it follows.
func TestBuildWatchPayloadSaysSurfaceAndFollowing(t *testing.T) {
	p := buildWatchPayload("s1", "sub-1", []string{"p1"}, []string{"p1"}, true)
	if p["surface"] != "cli" || p["following"] != true || p["action"] != "watch" || p["share_id"] != "s1" {
		t.Fatalf("payload = %v", p)
	}
	if q := buildWatchPayload("s1", "sub-1", nil, nil, false); q["following"] != false {
		t.Fatalf("not following = %v", q)
	}
}

// ##upstream follow on|off [--share <id>].
func TestRunUpstreamFollow(t *testing.T) {
	for _, c := range []struct {
		args     []string
		mirrored []string
		share    string
		on       bool
		wantErr  string
	}{
		{[]string{"on"}, []string{"s1"}, "s1", true, ""},
		{[]string{"off"}, []string{"s1"}, "s1", false, ""},
		{[]string{"on", "--share", "s2"}, []string{"s1", "s2"}, "s2", true, ""},
		{[]string{"on"}, []string{"s1", "s2"}, "", false, "--share"},
		{[]string{"on"}, nil, "", false, "not mirroring"},
		{[]string{"maybe"}, []string{"s1"}, "", false, "usage"},
		{nil, []string{"s1"}, "", false, "usage"},
	} {
		share, on, err := runUpstreamFollow(c.args, c.mirrored)
		if c.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("%v: err=%v, want %q", c.args, err, c.wantErr)
			}
			continue
		}
		if err != nil || share != c.share || on != c.on {
			t.Errorf("%v: %q %v %v", c.args, share, on, err)
		}
	}
}

// The listener reads {pane_id} off .focus; anything else is dropped.
func TestDecodeShareFocus(t *testing.T) {
	if id, ok := decodeShareFocus([]byte(`{"pane_id":"p2"}`)); !ok || id != "p2" {
		t.Fatalf("%q %v", id, ok)
	}
	for _, bad := range []string{``, `{}`, `{"pane_id":""}`, `not json`, `{"pane_id":7}`} {
		if _, ok := decodeShareFocus([]byte(bad)); ok {
			t.Errorf("%q decoded", bad)
		}
	}
}

// Remote-host tabs are mirror tabs too, but not shares.
func TestMirroredShareIDsSkipRemoteHostTabs(t *testing.T) {
	w := &WorkspaceActor{mirrorTabs: []*mirrorTab{{shareID: "s1"}, {shareID: "host-tab", host: "devbox"}, {shareID: ""}}}
	if got := w.mirroredShareIDs(); len(got) != 1 || got[0] != "s1" {
		t.Fatalf("mirrored = %v", got)
	}
}
