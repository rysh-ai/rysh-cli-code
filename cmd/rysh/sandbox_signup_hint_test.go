// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
)

// The hint after a sign-up never tells the person to put the key itself in rysh.config.yaml (CD2, security-lead
// ledger 167): the key goes to the secrets tier and the YAML holds only the ${RYSH_UPSTREAM_API_KEY} reference.
func TestSandboxSignupHintKeepsTheKeyOutOfTheConfigFile(t *testing.T) {
	const key = "test-only-not-a-credential"
	t.Setenv("RYSH_SANDBOX_DIR", t.TempDir())
	var out bytes.Buffer
	st := signupState{Server: "https://rysh.example/"}
	code, err := signupComplete(hosted.AgentSignupStatus{Status: "complete", WorkspaceID: "ws9", KeyPreset: "sandbox-ci", APIKey: key},
		st, filepath.Join(t.TempDir(), "pending.json"), false, &out)
	if code != 0 || err != nil {
		t.Fatalf("signupComplete = %d %v", code, err)
	}
	got := out.String()
	if strings.Contains(got, key) {
		t.Fatal("the key was printed")
	}
	for _, want := range []string{"upstream.api_key: ${RYSH_UPSTREAM_API_KEY}", filepath.Join(".rysh", "secrets", "default", "RYSH_UPSTREAM_API_KEY"),
		"upstream.url https://rysh.example", "upstream.workspace_id ws9"} {
		if !strings.Contains(got, want) {
			t.Errorf("hint has no %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "as upstream.api_key") || strings.Contains(got, "key from that file") {
		t.Errorf("hint tells the person to put the key itself in rysh.config.yaml:\n%s", got)
	}
}
