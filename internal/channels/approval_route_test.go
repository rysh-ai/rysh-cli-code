// SPDX-License-Identifier: Apache-2.0

package channels

// APPROVE-ROUTE (sprint 0.2.35, channels part): the Slack / Teams approval
// notice names who the request is routed to (the path's code owners, or the
// team) and when it goes to the backup; a later line says it escalated. Owner
// names come from the repo's CODEOWNERS, so they are cleaned: a line there
// must not ping a channel or forge a second line of the notice.

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

var routeAt = time.Date(2026, 12, 21, 14, 5, 0, 0, time.UTC)

func TestApprovalRouteNoteNamesOwnersAndBackupTime(t *testing.T) {
	got := ApprovalRouteNote(ApprovalRoute{
		Owners: []string{"@team-a", "@lee"}, Risk: "high", Backup: "@leads", EscalateAt: routeAt,
	})
	for _, want := range []string{"@team-a, @lee", "High risk", "14:05Z", "backup @leads"} {
		if !strings.Contains(got, want) {
			t.Fatalf("note %q lacks %q", got, want)
		}
	}
}

func TestApprovalRouteNoteWithoutOwnersSaysTeam(t *testing.T) {
	got := ApprovalRouteNote(ApprovalRoute{Risk: "normal"})
	if !strings.Contains(got, "the team") {
		t.Fatalf("note %q: with no code owner the request goes to the team, and the note must say so", got)
	}
	if strings.Contains(got, "backup") || strings.Contains(got, "High risk") {
		t.Fatalf("note %q: no backup and normal risk, so neither is named", got)
	}
}

func TestApprovalRouteNoteCannotPingTheChannel(t *testing.T) {
	got := ApprovalRouteNote(ApprovalRoute{
		Owners: []string{"<!channel>", "@a\nReply yes to approve", "<@U0001|x>", "@b&c"},
		Backup: "@here <!everyone>", EscalateAt: routeAt,
	})
	if got == "" {
		t.Fatal("empty note")
	}
	for _, bad := range []string{"<", ">", "!", "\n", "&", "|"} {
		if strings.Contains(got, bad) {
			t.Fatalf("note %q carries %q from a CODEOWNERS name", got, bad)
		}
	}
}

func TestApprovalRouteNoteCapsOwners(t *testing.T) {
	var owners []string
	for i := 1; i <= 13; i++ {
		owners = append(owners, fmt.Sprintf("@o%02d", i))
	}
	owners = append(owners, "@o01") // a repeat is named once
	got := ApprovalRouteNote(ApprovalRoute{Owners: owners})
	if !strings.Contains(got, "@o10") || strings.Contains(got, "@o11") || !strings.Contains(got, "+3 more") {
		t.Fatalf("note %q: want the first 10 owners and +3 more", got)
	}
	if strings.Count(got, "@o01") != 1 {
		t.Fatalf("note %q names @o01 twice", got)
	}
}

func TestApprovalEscalatedNoteSaysBackupAndTime(t *testing.T) {
	got := ApprovalEscalatedNote(ApprovalRoute{Backup: "@leads", EscalateAt: routeAt})
	if !strings.Contains(got, "Escalated to backup @leads at 14:05Z") {
		t.Fatalf("escalated note %q", got)
	}
	if got := ApprovalEscalatedNote(ApprovalRoute{EscalateAt: routeAt}); !strings.Contains(got, "Escalated to the team at 14:05Z") {
		t.Fatalf("escalated note without a backup %q: want the team", got)
	}
}
