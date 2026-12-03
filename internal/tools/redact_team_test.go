// SPDX-License-Identifier: Apache-2.0

package tools

import (
	"strings"
	"testing"
)

// T1b: the one-line summary that goes to the team passes the same redaction
// as pane_tail (known session secret values, then the SecretNAT detectors).
func TestRedactSecretsForTeam(t *testing.T) {
	got := RedactSecrets("deploy with hunter2-known-value-t1b now", []string{"hunter2-known-value-t1b"})
	if strings.Contains(got, "hunter2-known-value-t1b") || !strings.Contains(got, "[redacted:") {
		t.Fatalf("known value not redacted: %q", got)
	}
	if got := RedactSecrets("plain text", nil); got != "plain text" {
		t.Fatalf("plain text changed: %q", got)
	}
}
