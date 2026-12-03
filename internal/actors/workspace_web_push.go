// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
	"github.com/rysh-ai/rysh-cli-code/internal/needsyou"
	"github.com/rysh-ai/rysh-cli-code/internal/web"
)

// webPushBridge is the web UI's push API backend (W5), or nil: on only with notify.needs_you.push: rysh and
// an upstream block that can reach the server (the push sink's own rule, cmd/rysh notify_cmd.go).
func webPushBridge(cfg config.Config) web.PushBridge {
	if cfg.NotifyNeedsYou.Push != "rysh" {
		return nil
	}
	conn := hosted.Conn{URL: cfg.Upstream.URL, APIKey: cfg.Upstream.APIKey, WorkspaceID: cfg.Upstream.Workspace}
	if conn.Validate() != nil {
		return nil
	}
	store := needsyou.NewSubscriptionStore(needsyou.SubscriptionsPath(cfg.RyshDir))
	return needsyou.NewPushBridge(store, needsyou.PushConn{URL: conn.URL, APIKey: conn.APIKey, WorkspaceID: conn.WorkspaceID})
}
