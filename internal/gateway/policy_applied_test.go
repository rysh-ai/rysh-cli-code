// SPDX-License-Identifier: Apache-2.0

package gateway

import "testing"

// SC-E8 design §2.2 item 4 (security-lead GO ledger 441): the policy pull
// carries the version this daemon applied, so an admin sees which machines run
// which version. Only a server-minted daemon id is sent (the server writes the
// caller's own row, bound to its key), and only a version token: "v<n>" or
// "failed".
func TestPullPolicyReportsTheAppliedVersion(t *testing.T) {
	const minted = "0123456789abcdef0123456789abcdef"
	stub := newUpstreamStub(1)
	stub.policyBody = "proxy:\n  required: true\n"
	stub.policyETag = `"v4-20"`
	c := newClient(t, stub, minted)

	c.PullPolicy(t.Context()) // nothing applied yet: no report
	if got := stub.appliedHdrs[0]; got != [2]string{} {
		t.Fatalf("first pull sent %v before anything was applied", got)
	}
	c.SetPolicyApplied("v4")
	c.PullPolicy(t.Context())
	if got := stub.appliedHdrs[1]; got != [2]string{minted, "v4"} {
		t.Fatalf("applied v4: headers %v", got)
	}
	c.SetPolicyApplied("failed")
	c.PullPolicy(t.Context())
	if got := stub.appliedHdrs[2][1]; got != "failed" {
		t.Fatalf("failed: header %q", got)
	}
	for _, bad := range []string{"", "v", "4", "v4\r\nX: y", "ok"} {
		c.SetPolicyApplied(bad) // ignored: the last good token stays
	}
	c.PullPolicy(t.Context())
	if got := stub.appliedHdrs[3][1]; got != "failed" {
		t.Fatalf("a bad token replaced the report: %q", got)
	}
}

func TestPullPolicyReportsOnlyAMintedDaemonID(t *testing.T) {
	stub := newUpstreamStub(1)
	stub.policyBody = "proxy: {}\n"
	stub.policyETag = `"v1-9"`
	c := newClient(t, stub, "my-session") // the session-name fallback, not a server-minted id
	c.SetPolicyApplied("v1")
	c.PullPolicy(t.Context())
	if got := stub.appliedHdrs[0]; got != [2]string{} {
		t.Fatalf("a fallback id sent %v", got)
	}
}
