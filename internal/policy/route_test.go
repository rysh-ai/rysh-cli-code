// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"testing"
	"time"
)

// approval.route names the backup group and how long the owners have, per
// risk (APPROVE-ROUTE, sprint 0.2.35).
func TestApprovalRouteParsed(t *testing.T) {
	p, err := parse([]byte("approval:\n  route:\n    backup: leads\n    high_after: 10m\n    normal_after: 2h\n"), "policy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if p.Route.Backup != "leads" || p.Route.After(true) != 10*time.Minute || p.Route.After(false) != 2*time.Hour {
		t.Fatalf("route = %+v", p.Route)
	}
}

// With no block, high risk escalates after 15 minutes and normal after 60.
func TestApprovalRouteDefaults(t *testing.T) {
	p, err := parse([]byte("bash:\n  deny: [\"rm -rf *\"]\n"), "policy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if p.Route.Backup != "" || p.Route.After(true) != 15*time.Minute || p.Route.After(false) != 60*time.Minute {
		t.Fatalf("defaults = %+v high %v normal %v", p.Route, p.Route.After(true), p.Route.After(false))
	}
}

// A route the gate cannot use fails the file closed, like any bad rule.
func TestApprovalRouteBadValuesFailClosed(t *testing.T) {
	for _, body := range []string{
		"approval:\n  route:\n    high_after: soon\n",
		"approval:\n  route:\n    high_after: 0s\n",
		"approval:\n  route:\n    normal_after: 48h\n",
		"approval:\n  route:\n    backup: \"<!channel>\"\n",
		"approval:\n  route:\n    nope: 1\n",
	} {
		if _, err := parse([]byte(body), "policy.yaml"); err == nil {
			t.Errorf("parse accepted %q", body)
		}
	}
}

// Merged: the org's backup group stands; each wait is the shorter of the two.
func TestApprovalRouteMergeOrgBackupShorterWait(t *testing.T) {
	org, err := parse([]byte("approval:\n  route:\n    backup: org-leads\n    high_after: 30m\n"), "org.yaml")
	if err != nil {
		t.Fatal(err)
	}
	proj, err := parse([]byte("approval:\n  route:\n    backup: team-x\n    high_after: 5m\n    normal_after: 90m\n"), "policy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m := Merge(org, proj)
	if m.Route.Backup != "org-leads" || m.Route.After(true) != 5*time.Minute || m.Route.After(false) != 60*time.Minute {
		t.Fatalf("merged route = %+v high %v normal %v", m.Route, m.Route.After(true), m.Route.After(false))
	}
}
