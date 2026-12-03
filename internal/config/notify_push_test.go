// SPDX-License-Identifier: Apache-2.0

package config

import (
	"strings"
	"testing"
)

// W5 (rysh W-G1): `notify.needs_you.push: rysh` sends "an agent needs you" to the browsers that subscribed in
// the web UI, through the rysh server (upstream). Only the value "rysh" is known; anything else is a problem
// line and leaves push off.
func TestNotifyNeedsYouPushRysh(t *testing.T) {
	n := loadNotify(t, "notify:\n  needs_you:\n    push: rysh\n").NotifyNeedsYou
	if !n.Enabled() || n.Push != "rysh" {
		t.Fatalf("push: rysh not loaded: %+v", n)
	}
	n = loadNotify(t, "notify:\n  needs_you:\n    push: ntfy\n").NotifyNeedsYou
	if n.Enabled() || n.Push != "" {
		t.Fatalf("unknown push target accepted: %+v", n)
	}
	if len(n.Problems) != 1 || !strings.Contains(n.Problems[0], "notify.needs_you.push") {
		t.Fatalf("problems = %v", n.Problems)
	}
}

// SC-C5b C5-1 (security-lead ledger 437): approving your own held call from
// the phone is its own opt-in, `notify.needs_you.approve: phone`, default off
// and never implied by push. Anything else is a problem line and leaves it off.
func TestNotifyNeedsYouApprovePhone(t *testing.T) {
	n := loadNotify(t, "notify:\n  needs_you:\n    push: rysh\n").NotifyNeedsYou
	if n.ApprovePhone {
		t.Fatal("push alone turned on approve from the phone")
	}
	n = loadNotify(t, "notify:\n  needs_you:\n    push: rysh\n    approve: phone\n").NotifyNeedsYou
	if !n.ApprovePhone {
		t.Fatalf("approve: phone not loaded: %+v", n)
	}
	n = loadNotify(t, "notify:\n  needs_you:\n    push: rysh\n    approve: always\n").NotifyNeedsYou
	if n.ApprovePhone || len(n.Problems) != 1 || !strings.Contains(n.Problems[0], "notify.needs_you.approve") {
		t.Fatalf("unknown approve value: %+v", n)
	}
}
