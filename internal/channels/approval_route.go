// SPDX-License-Identifier: Apache-2.0

package channels

// APPROVE-ROUTE (sprint 0.2.35, channels part): the lines a Slack / Teams
// approval notice carries about who the request is routed to. The daemon
// works out the route (CODEOWNERS owners, risk, backup group, escalation
// time); this file only words it. Owner and backup names come from a repo
// file, so only handle characters pass: no Slack mention syntax, no markup,
// no second line.

import (
	"fmt"
	"strings"
	"time"
)

// ApprovalRoute is who a held approval is routed to (APPROVE-ROUTE).
type ApprovalRoute struct {
	Owners     []string  // code owners of the paths, as CODEOWNERS names them; empty = the team
	Risk       string    // "high" or "normal"
	Backup     string    // the backup approver group; empty = the team
	EscalateAt time.Time // when an unanswered request goes to the backup; zero = never
}

const (
	routeMaxOwners = 10
	routeMaxName   = 64
)

// routeName keeps only handle characters (letters, digits, @ . _ / + -) and
// at most routeMaxName bytes of them.
func routeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("@._/+-", r)
		if !ok {
			continue
		}
		if b.Len() >= routeMaxName {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

func routeTime(t time.Time) string { return t.UTC().Format("15:04") + "Z" }

// ApprovalRouteNote is the notice line naming the route: the owners (at most
// routeMaxOwners, each once), the risk when high, and the backup with its time.
func ApprovalRouteNote(r ApprovalRoute) string {
	var names []string
	seen := map[string]bool{}
	for _, o := range r.Owners {
		n := routeName(o)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		names = append(names, n)
	}
	var b strings.Builder
	if len(names) == 0 {
		b.WriteString("Routed to the team (no code owner for these paths).")
	} else {
		shown := names
		if len(shown) > routeMaxOwners {
			shown = shown[:routeMaxOwners]
		}
		b.WriteString("Routed to the code owners: " + strings.Join(shown, ", "))
		if more := len(names) - len(shown); more > 0 {
			fmt.Fprintf(&b, " +%d more", more)
		}
		b.WriteString(".")
	}
	if r.Risk == "high" {
		b.WriteString(" High risk.")
	}
	if !r.EscalateAt.IsZero() {
		if backup := routeName(r.Backup); backup != "" {
			fmt.Fprintf(&b, " No answer by %s: it goes to backup %s.", routeTime(r.EscalateAt), backup)
		} else {
			fmt.Fprintf(&b, " No answer by %s: it goes to the team.", routeTime(r.EscalateAt))
		}
	}
	return b.String()
}

// ApprovalEscalatedNote is the line sent in the notice's thread when the
// request is still open at r.EscalateAt.
func ApprovalEscalatedNote(r ApprovalRoute) string {
	if backup := routeName(r.Backup); backup != "" {
		return fmt.Sprintf("Escalated to backup %s at %s.", backup, routeTime(r.EscalateAt))
	}
	return fmt.Sprintf("Escalated to the team at %s.", routeTime(r.EscalateAt))
}
