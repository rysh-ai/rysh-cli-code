// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
)

// The output after a sign-up never tells the person to put the key itself in
// rysh.config.yaml (CD2, security-lead ledger 167). Since SIGNUP-LOGIN
// (2026-12-22) it names no config file at all: the key stays in its owner-only
// file, and with no sign-in yet the workspace becomes the per-user sign-in.
func TestSandboxSignupHintKeepsTheKeyOutOfTheConfigFile(t *testing.T) {
	const key = "test-only-not-a-credential"
	t.Setenv("RYSH_SANDBOX_DIR", t.TempDir())
	for _, loginDir := range []string{"", filepath.Join(t.TempDir(), "aipod")} {
		var out bytes.Buffer
		st := signupState{Server: "https://rysh.example/"}
		code, err := signupComplete(hosted.AgentSignupStatus{Status: "complete", WorkspaceID: "ws9", KeyPreset: "sandbox-ci", APIKey: key},
			st, filepath.Join(t.TempDir(), "pending.json"), loginDir, false, &out)
		if code != 0 || err != nil {
			t.Fatalf("loginDir %q: signupComplete = %d %v", loginDir, code, err)
		}
		got := out.String()
		if strings.Contains(got, key) {
			t.Fatalf("loginDir %q: the key was printed", loginDir)
		}
		for _, bad := range []string{"rysh.config.yaml", "upstream.api_key", "as upstream.api_key", "key from that file"} {
			if strings.Contains(got, bad) {
				t.Errorf("loginDir %q: output names %q, a config file to put the key in:\n%s", loginDir, bad, got)
			}
		}
	}
}
