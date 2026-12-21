// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// OPENCODE-ADAPTER: OpenCode governed through its own config home, like codex
// (CODEX_HOME) and grok (GROK_HOME). Sources: anomalyco/opencode at
// fcafe023c487 (read 2026-12-07) and opencode.ai/docs (config, providers,
// policies, troubleshooting), cited where each is used.

// openCodeAnthropicPin is the provider setting that points OpenCode's
// Anthropic package at baseURL. The package's own default is
// https://api.anthropic.com/v1 and it adds /messages
// (packages/ai/src/protocols/anthropic-messages.ts), so the proxy takes the
// same /v1 the codex and grok adapters do.
func openCodeAnthropicPin(baseURL string) map[string]any {
	return map[string]any{"anthropic": map[string]any{"settings": map[string]any{"baseURL": baseURL + "/v1"}}}
}

// openCodeAdaptEnv gives OpenCode a rysh-owned config home and pins its
// Anthropic provider at the proxy, in three layers:
//
//   - OPENCODE_CONFIG_DIR replaces the global config directory
//     (packages/util/src/global.ts); its opencode.json pins the endpoint and
//     denies every provider but anthropic. Policies from the global file
//     outrank a project's (opencode.ai/docs/policies: "A repository cannot
//     re-enable a provider you deny globally"), so a project cannot bring
//     back a provider that goes around the proxy (a ChatGPT or Claude Agent
//     sign-in, OpenCode Go, its own custom provider).
//   - OPENCODE_CONFIG_CONTENT carries the same pin. Ordinary settings let the
//     nearest file win, but this content loads above every project file
//     (packages/core/src/config.ts: above = [content, managed]), so a
//     project's own baseURL does not move the endpoint.
//   - XDG_STATE_HOME is the home's own: clients find OpenCode's shared
//     background service by its registration there
//     (packages/cli/src/services/service-config.ts), so the pane's opencode
//     starts its own service with this environment instead of joining one
//     started elsewhere with the user's config.
//
// The data directory (sessions, the database, /connect credentials) stays the
// user's. Only managed settings outrank the pin: the system directory and
// macOS managed preferences, which only an administrator writes. Strict mode
// also refuses a project file that sets an endpoint (OpenCodeProjectEndpoint).
func openCodeAdaptEnv(baseURL, dir string) ([]string, error) {
	if dir == "" {
		return nil, fmt.Errorf("opencode adapter: no directory for its config home")
	}
	cfgDir, stateDir := filepath.Join(dir, "config"), filepath.Join(dir, "state")
	for _, d := range []string{dir, cfgDir, stateDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, fmt.Errorf("opencode adapter: %w", err)
		}
		if err := os.Chmod(d, 0o700); err != nil {
			return nil, fmt.Errorf("opencode adapter: %w", err)
		}
	}
	file, err := json.MarshalIndent(map[string]any{
		"$schema":   "https://opencode.ai/config.json",
		"providers": openCodeAnthropicPin(baseURL),
		"policies": []map[string]string{
			{"action": "provider.use", "resource": "*", "effect": "deny"},
			{"action": "provider.use", "resource": "anthropic", "effect": "allow"},
		},
	}, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("opencode adapter: %w", err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "opencode.json"), append(file, '\n'), 0o600); err != nil {
		return nil, fmt.Errorf("opencode adapter: %w", err)
	}
	content, err := json.Marshal(map[string]any{"providers": openCodeAnthropicPin(baseURL)})
	if err != nil {
		return nil, fmt.Errorf("opencode adapter: %w", err)
	}
	return []string{
		"OPENCODE_CONFIG_DIR=" + cfgDir,
		"OPENCODE_CONFIG_CONTENT=" + string(content),
		"XDG_STATE_HOME=" + stateDir,
	}, nil
}

// openCodeConfigNames are OpenCode's config file names
// (packages/core/src/config/discovery.ts).
var openCodeConfigNames = []string{"opencode.json", "opencode.jsonc"}

// OpenCodeProjectEndpoint is the project config file that sets a provider
// endpoint (a baseURL, in any letter case) for OpenCode started in dir, or "".
// OpenCode reads opencode.json(c) and .opencode/opencode.json(c) in dir and
// every directory above it (opencode.ai/docs/config), so this does too, closest
// first. It is a text match, not a JSONC parse: a comment that says baseURL
// counts, which errs toward refusing. An unreadable file counts as clean,
// because OpenCode cannot read it either.
func OpenCodeProjectEndpoint(dir string) string {
	if dir == "" {
		return ""
	}
	dir = filepath.Clean(dir)
	for {
		for _, sub := range []string{"", ".opencode"} {
			for _, name := range openCodeConfigNames {
				path := filepath.Join(dir, sub, name)
				b, err := os.ReadFile(path)
				if err == nil && strings.Contains(strings.ToLower(string(b)), "baseurl") {
					return path
				}
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}
