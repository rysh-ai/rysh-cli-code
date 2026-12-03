// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"fmt"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/cli"
)

// rysh exec --json names a missing session with a stable code, so a caller
// (rysh-server C6c) matches the code, not the text.
func TestExecErrorCodeForAMissingSession(t *testing.T) {
	if got := execErrorCode(fmt.Errorf("wrapped: %w", &cli.SessionNotFoundError{Name: "work"})); got != "session_not_found" {
		t.Fatalf("code %q", got)
	}
	if got := execErrorCode(errors.New("boom")); got != "" {
		t.Fatalf("an other error has a code: %q", got)
	}
	r := execResult{Status: 1, Command: "##x", Error: `session "work" not found`, Code: "session_not_found"}
	if line := jsonLine(r); line != `{"ok":false,"status":1,"command":"##x","error":"session \"work\" not found","code":"session_not_found","status_aware":false}` {
		t.Fatalf("json %s", line)
	}
}
