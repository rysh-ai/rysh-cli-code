// SPDX-License-Identifier: Apache-2.0

package main

// ASSIST-SMOKE S5 / design 144 D10 m3 (2026-12-14): the hosted assistant's
// sandbox gets its model only from the environment. The credentials proxy gives
// the guest <KeyEnv> = a placeholder and <BaseURLEnv> = the proxy route, and the
// server's setup line (m2) puts RYSH_PROVIDER / RYSH_API_URL / RYSH_API_KEY in
// front of `rysh assistant` from those. There is no config file and no TTY.
//   H1 that env alone resolves provider, proxy URL and key (anthropic, openai,
//      gemini through its OpenAI-compatible base);
//   H2 `rysh assistant --channel slack` with it reaches the channel step with no
//      prompt, and writes no key into any file;
//   H3 guard: with no provider env the headless run keeps today's error.
// The humanoid keeps that URL and key for a same-family profile pin: E33
// (internal/actors/e33_humanoid_provider_key_test.go).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

const hostedPlaceholder = "rysh-ph-0123456789abcdef"

// hostedCleanHome keeps a user-level config on the test machine out of reach.
func hostedCleanHome(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
}

func hostedModelEnv(t *testing.T, provider, url string) {
	t.Helper()
	hostedCleanHome(t)
	for _, v := range []string{"OPENAI_API_KEY", "GEMINI_API_KEY", "GOOGLE_API_KEY"} {
		t.Setenv(v, "")
	}
	t.Setenv("RYSH_PROVIDER", provider)
	t.Setenv("RYSH_API_URL", url)
	t.Setenv("RYSH_API_KEY", hostedPlaceholder)
}

// hostedNoSlackTokens leaves the Slack token names unresolved, so the bring-up
// summary reports them and never calls Slack (the test stays offline).
func hostedNoSlackTokens(t *testing.T) {
	t.Helper()
	t.Setenv("ASSISTANT_SLACK_BOT_TOKEN", "")
	t.Setenv("ASSISTANT_SLACK_APP_TOKEN", "")
}

func hostedSlackArgs() []string {
	return []string{"--session", "assistant", "--channel", "slack", "--owner", "U0123ABCD",
		"--bot-token-env", "ASSISTANT_SLACK_BOT_TOKEN", "--app-token-env", "ASSISTANT_SLACK_APP_TOKEN", "--no-verify"}
}

func TestAssistantHostedEnvResolvesProxyModel(t *testing.T) {
	for _, tc := range []struct{ provider, url string }{
		{"anthropic", "http://10.0.0.1:7070/anthropic"},
		{"openai", "http://10.0.0.1:7070/openai/v1"},
		{"gemini", "http://10.0.0.1:7070/gemini/v1beta/openai"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			chdirTemp(t)
			hostedModelEnv(t, tc.provider, tc.url)
			cfg := config.Load()
			if cfg.ProviderName != tc.provider || cfg.APIURL != tc.url {
				t.Fatalf("provider/url = %q/%q, want %q/%q", cfg.ProviderName, cfg.APIURL, tc.provider, tc.url)
			}
			if cfg.APIKey != hostedPlaceholder {
				t.Fatal("RYSH_API_KEY with RYSH_API_URL set did not become the provider key")
			}
		})
	}
}

func TestAssistantHostedEnvReachesChannelWithoutTTY(t *testing.T) {
	dir := chdirTemp(t)
	hostedModelEnv(t, "anthropic", "http://10.0.0.1:7070/anthropic")
	t.Setenv("ANTHROPIC_API_KEY", hostedPlaceholder)
	hostedNoSlackTokens(t)

	if err := runAssistant(config.Load(), "", hostedSlackArgs()); err != nil {
		t.Fatalf("runAssistant with the delivered provider: %v", err)
	}
	fm, _ := parseAssistantSkill(t, assistantSkillPath())
	if fm.Provider != "anthropic" {
		t.Errorf("profile provider = %q, want anthropic", fm.Provider)
	}
	if cc, ok := fm.Contacts["slack"]; !ok || len(cc.Allowlist) != 1 || cc.Allowlist[0] != "U0123ABCD" {
		t.Errorf("slack contact = %+v, want the owner seed", fm.Contacts["slack"])
	}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if b, rerr := os.ReadFile(p); rerr == nil && strings.Contains(string(b), hostedPlaceholder) {
			t.Errorf("%s holds the delivered key", p)
		}
		return nil
	})
}

func TestAssistantHostedNoProviderKeepsError(t *testing.T) {
	chdirTemp(t)
	hostedCleanHome(t)
	hostedNoSlackTokens(t)
	for _, v := range []string{"OPENAI_API_KEY", "GEMINI_API_KEY", "GOOGLE_API_KEY"} {
		t.Setenv(v, "")
	}
	err := runAssistant(config.Load(), "", hostedSlackArgs())
	if err == nil || !strings.Contains(err.Error(), "no provider configured") {
		t.Fatalf("err = %v, want the no-provider error", err)
	}
}
