// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/agentcli"
)

func TestAgentsCmdListsTheFourWithProxyAndAuth(t *testing.T) {
	deps := agentcli.Deps{
		LookPath: func(n string) (string, error) {
			if n == "claude" {
				return "/b/claude", nil
			}
			return "", errors.New("no")
		},
		Run: func(context.Context, string, string, ...string) ([]byte, error) {
			return []byte(`{"loggedIn":true}`), nil
		},
		Getenv: func(string) string { return "" },
	}
	var out bytes.Buffer
	runAgentsCmd(context.Background(), &out, deps)
	s := out.String()
	for _, want := range []string{"claude", "codex", "opencode", "cursor", "ready", "not installed", "cannot govern"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q:\n%s", want, s)
		}
	}
}
