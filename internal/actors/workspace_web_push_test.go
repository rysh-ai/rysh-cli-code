// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// W5: the web UI's push API is on only when notify.needs_you.push is rysh and the upstream block can reach
// the server (https, key, workspace id) — the same rule as the push sink.
func TestWebPushBridgeOnlyWhenConfigured(t *testing.T) {
	cfg := config.Config{}
	if webPushBridge(cfg) != nil {
		t.Fatal("bridge with no push config")
	}
	cfg.NotifyNeedsYou.Push = "rysh"
	if webPushBridge(cfg) != nil {
		t.Fatal("bridge with no upstream")
	}
	cfg.Upstream.URL = "https://rysh.ai"
	cfg.Upstream.APIKey = "rysh_k"
	cfg.Upstream.Workspace = "ws-1"
	cfg.RyshDir = t.TempDir()
	if webPushBridge(cfg) == nil {
		t.Fatal("no bridge with push + upstream")
	}
}
