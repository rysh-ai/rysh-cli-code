// SPDX-License-Identifier: Apache-2.0

package main

// W5 (rysh W-G1): `notify.needs_you.push: rysh` builds the push sink from the upstream block (server URL,
// workspace key, workspace id); without them it is a configuration error that names what is missing.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

func TestNeedsYouPushSinkFromUpstream(t *testing.T) {
	cfg := config.Config{NotifyNeedsYou: config.NotifyNeedsYouConfig{Push: "rysh"}}
	cfg.Upstream.URL = "https://rysh.ai"
	cfg.Upstream.APIKey = "rysh_testkey"
	cfg.Upstream.Workspace = "11111111-2222-3333-4444-555555555555"
	stubMintDaemonID(t, "0123456789abcdef0123456789abcdef", nil)
	sinks, err := buildNeedsYouSinks(cfg, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(sinks) != 2 || sinks[0].Name() != "push" || sinks[1].Name() != "account-push" {
		t.Fatalf("sinks = %v", sinks)
	}
}

func stubMintDaemonID(t *testing.T, id string, err error) {
	t.Helper()
	old := mintDaemonID
	mintDaemonID = func(context.Context, config.UpstreamConfig, string, string) (string, error) { return id, err }
	t.Cleanup(func() { mintDaemonID = old })
}

// qa 11-17 (G1b): with no daemon id (an expired upstream key: 401) the
// account-push sink was left out with no line; `notify test` now says it is
// off and why, and fails.
func TestNotifyTestSaysAccountPushIsOff(t *testing.T) {
	cfg := config.Config{NotifyNeedsYou: config.NotifyNeedsYouConfig{Push: "rysh"}}
	cfg.Upstream.URL = "https://rysh.ai"
	cfg.Upstream.APIKey = "rysh_testkey"
	cfg.Upstream.Workspace = "11111111-2222-3333-4444-555555555555"
	cfg.RyshDir = t.TempDir()
	stubMintDaemonID(t, "", errors.New("register daemon: HTTP 401"))
	var out strings.Builder
	err := runNotifyCmd(cfg, []string{"notify", "test"}, &out)
	if err == nil || !strings.Contains(out.String(), "push: no subscriptions\n") || !strings.Contains(out.String(), "account-push: off (no daemon id: register daemon: HTTP 401)\n") {
		t.Fatalf("err %v out %q", err, out.String())
	}
	if strings.Contains(out.String(), "rysh_testkey") {
		t.Fatal("the key is printed")
	}
}

func TestNeedsYouPushSinkNeedsUpstream(t *testing.T) {
	for name, set := range map[string]func(*config.Config){
		"no key":       func(c *config.Config) { c.Upstream.URL = "https://rysh.ai"; c.Upstream.Workspace = "ws" },
		"no workspace": func(c *config.Config) { c.Upstream.URL = "https://rysh.ai"; c.Upstream.APIKey = "rysh_k" },
		"http server": func(c *config.Config) {
			c.Upstream.URL = "http://rysh.ai"
			c.Upstream.APIKey = "rysh_k"
			c.Upstream.Workspace = "ws"
		},
	} {
		cfg := config.Config{NotifyNeedsYou: config.NotifyNeedsYouConfig{Push: "rysh"}}
		set(&cfg)
		_, err := buildNeedsYouSinks(cfg, t.TempDir(), nil)
		if err == nil || !strings.Contains(err.Error(), "notify.needs_you.push") {
			t.Errorf("%s: err = %v", name, err)
			continue
		}
		if strings.Contains(err.Error(), "rysh_k") {
			t.Errorf("%s: error carries the key: %v", name, err)
		}
	}
}
