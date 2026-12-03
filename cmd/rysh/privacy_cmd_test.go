// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

func TestPrivacyCmdListsEveryPathAndTheMode(t *testing.T) {
	t.Setenv(localonly.EnvVar, "")
	localonly.Set(false)
	var out bytes.Buffer
	cfg := config.Config{ActivationReport: true}
	cfg.APIURL = "https://api.anthropic.com"
	runPrivacyCmd(cfg, &out)
	s := out.String()
	if !strings.Contains(s, "local-only mode: off") {
		t.Errorf("mode line missing:\n%s", s)
	}
	for _, p := range localonly.Paths {
		if !strings.Contains(s, p.Name) {
			t.Errorf("path %q missing:\n%s", p.Name, s)
		}
	}
	if !strings.Contains(s, "https://api.anthropic.com") {
		t.Errorf("provider endpoint missing:\n%s", s)
	}

	t.Setenv(localonly.EnvVar, "1")
	out.Reset()
	runPrivacyCmd(cfg, &out)
	s = out.String()
	if !strings.Contains(s, "local-only mode: on") {
		t.Errorf("mode line missing:\n%s", s)
	}
	for _, p := range localonly.Paths {
		for _, line := range strings.Split(s, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), p.Name+":") && !strings.Contains(line, "blocked") {
				t.Errorf("with local-only on, %q reads %q", p.Name, line)
			}
		}
	}
}
