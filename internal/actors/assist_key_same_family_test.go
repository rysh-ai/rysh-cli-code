// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// ASSIST-LIVE 2026-12-07 13:34Z: the founder's Slack DM reached the assistant
// and it answered "the model call failed". The project config's provider is
// `claude` with an empty api_key (the daemon normally takes ANTHROPIC_API_KEY
// from its environment); the assistant profile pins `model:` in the same
// family, so providerOverrideConfig kept that EMPTY configured key and never
// asked the ##secret store, where ANTHROPIC_API_KEY is stored. A daemon with a
// clean environment (credless, a systemd user unit on a server) has no key.
//   K1 same family + empty configured key: the key comes from the store;
//   K2 guard: a configured key still wins over the store (E33 rule kept);
//   K3 (LOW-AK1, security-lead-rysh-code 16105): the store key goes only to an
//      empty or official API URL, never to a custom one (a proxy, a gateway);
//   K4 the official URL, in any spelling config accepts, still gets it.

func TestAssistKeySameFamilyEmptyConfigKeyFromSecretStore(t *testing.T) {
	e33ProjectDir(t)
	t.Setenv("ANTHROPIC_API_KEY", "")
	_ = os.Unsetenv("ANTHROPIC_API_KEY")
	e33WriteSecret(t, "default", "ANTHROPIC_API_KEY", "project-anthropic-key")

	w := e33Workspace()
	h := &HumanoidActor{
		name:          "assistant",
		provider:      "anthropic",
		providerModel: "claude-opus-4-8",
		cfg:           config.Config{ProviderName: "claude"},
		secrets:       w.childSecretResolver(),
	}
	cfg := h.providerOverrideConfig(providerFamily("anthropic"))
	if cfg.APIKey != "project-anthropic-key" {
		t.Fatal("same-family pin with an empty configured key did not take ANTHROPIC_API_KEY from the ##secret store")
	}
	if cfg.APIURL != "" || cfg.ProviderName != "claude" {
		t.Fatalf("provider/url = %q/%q, want the configured claude and the default URL kept", cfg.ProviderName, cfg.APIURL)
	}
	if cfg.DefaultModel != "claude-opus-4-8" {
		t.Fatalf("model = %q, want the pinned claude-opus-4-8", cfg.DefaultModel)
	}
}

func TestAssistKeySameFamilyConfiguredKeyWins(t *testing.T) {
	e33ProjectDir(t)
	e33WriteSecret(t, "default", "ANTHROPIC_API_KEY", "project-anthropic-key")

	w := e33Workspace()
	h := &HumanoidActor{
		name:          "assistant",
		provider:      "anthropic",
		providerModel: "claude-opus-4-8",
		cfg:           config.Config{ProviderName: "claude", APIKey: "session-config-key"},
		secrets:       w.childSecretResolver(),
	}
	if got := h.providerOverrideConfig(providerFamily("anthropic")).APIKey; got != "session-config-key" {
		t.Fatal("a configured key lost to the ##secret store on a same-family pin")
	}
}

func TestAssistKeyStoreKeyNeverToCustomURL(t *testing.T) {
	e33ProjectDir(t)
	t.Setenv("ANTHROPIC_API_KEY", "")
	_ = os.Unsetenv("ANTHROPIC_API_KEY")
	e33WriteSecret(t, "default", "ANTHROPIC_API_KEY", "project-anthropic-key")

	w := e33Workspace()
	for _, u := range []string{"http://127.0.0.1:1", "https://gateway.example.com", "https://api.anthropic.com.example.com"} {
		h := &HumanoidActor{
			name:          "assistant",
			provider:      "anthropic",
			providerModel: "claude-opus-4-8",
			cfg:           config.Config{ProviderName: "claude", APIURL: u},
			secrets:       w.childSecretResolver(),
		}
		if got := h.providerOverrideConfig(providerFamily("anthropic")).APIKey; got != "" {
			t.Errorf("api_url %s: the store key was sent to a custom URL", u)
		}
	}
}

func TestAssistKeyStoreKeyToOfficialURL(t *testing.T) {
	e33ProjectDir(t)
	t.Setenv("ANTHROPIC_API_KEY", "")
	_ = os.Unsetenv("ANTHROPIC_API_KEY")
	e33WriteSecret(t, "default", "ANTHROPIC_API_KEY", "project-anthropic-key")

	w := e33Workspace()
	for _, u := range []string{"https://api.anthropic.com", "https://api.anthropic.com/", " HTTPS://API.ANTHROPIC.COM "} {
		h := &HumanoidActor{
			name:          "assistant",
			provider:      "anthropic",
			providerModel: "claude-opus-4-8",
			cfg:           config.Config{ProviderName: "claude", APIURL: u},
			secrets:       w.childSecretResolver(),
		}
		if got := h.providerOverrideConfig(providerFamily("anthropic")).APIKey; got != "project-anthropic-key" {
			t.Errorf("api_url %q: the official URL did not get the store key", u)
		}
	}
}
