// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"net"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
	"github.com/rysh-ai/rysh-cli-code/internal/proxy"
)

func proxyAccountWorkspace(t *testing.T, secrets map[string]string) *WorkspaceActor {
	t.Helper()
	w := accountWorkspace(secrets)
	w.cfg = config.Config{Proxy: config.ProxyConfig{Enabled: true}}
	w.policy = policy.Empty()
	t.Cleanup(func() { w.stopProxy(); proxy.SetEndpoint("") })
	return w
}

// TestProxySwitchMakesAccountActive: ##proxy switch <name> is ##claude account
// use <name>, and the running proxy reads the new account from then on.
func TestProxySwitchMakesAccountActive(t *testing.T) {
	accountHome(t)
	w := proxyAccountWorkspace(t, map[string]string{
		"CLAUDE_MAIN_OAUTH_TOKEN":   fixtureAccountA,
		"CLAUDE_SECOND_OAUTH_TOKEN": "fixture-account-b",
	})
	w.startProxy()
	if w.proxyServer == nil || !w.proxyServer.FollowsClaudeAccount() {
		t.Fatal("the proxy did not start following the claude account")
	}

	var out strings.Builder
	w.handleProxyCommand(&out, "pane-1", []string{"switch", "main"})
	if tok, ok := claudeAccountProxySource(); !ok || tok != fixtureAccountA {
		t.Fatalf("after switch main the proxy source reads ok=%v (want the main token)", ok)
	}
	if s := out.String(); !strings.Contains(s, "switch on their next request") || strings.Contains(s, fixtureAccountA) {
		t.Fatalf("switch output:\n%s", s)
	}

	out.Reset()
	w.handleProxyCommand(&out, "pane-1", []string{"switch", "second"})
	if tok, _ := claudeAccountProxySource(); tok != "fixture-account-b" {
		t.Fatal("second switch did not move the proxy source")
	}

	out.Reset()
	w.handleProxyCommand(&out, "pane-1", []string{"status"})
	if s := out.String(); !strings.Contains(s, "claude acct second") {
		t.Fatalf("status does not name the active account:\n%s", s)
	}
}

func TestProxySwitchNeedsOneName(t *testing.T) {
	accountHome(t)
	w := proxyAccountWorkspace(t, nil)
	var out strings.Builder
	w.handleProxyCommand(&out, "pane-1", []string{"switch", "a", "b"})
	if !strings.Contains(out.String(), "usage: ##proxy switch <account>") {
		t.Fatalf("output:\n%s", out.String())
	}
	out.Reset()
	w.handleProxyCommand(&out, "pane-1", []string{"switch", "nosuch"})
	if !strings.Contains(out.String(), "no secret CLAUDE_NOSUCH_OAUTH_TOKEN") {
		t.Fatalf("output:\n%s", out.String())
	}
}

func TestProxyStatusNoAccount(t *testing.T) {
	accountHome(t)
	w := proxyAccountWorkspace(t, nil)
	w.startProxy()
	var out strings.Builder
	w.renderProxyStatus(&out)
	if !strings.Contains(out.String(), "claude acct none active") {
		t.Fatalf("status:\n%s", out.String())
	}
}

// TestProxyRestartKeepsEndpoint: every pane's ANTHROPIC_BASE_URL names the
// proxy's port, so ##proxy off/on must come back on the same one.
func TestProxyRestartKeepsEndpoint(t *testing.T) {
	accountHome(t)
	w := proxyAccountWorkspace(t, nil)
	w.startProxy()
	first := w.proxyServer.BaseURL()
	w.stopProxy()
	w.startProxy()
	if w.proxyServer == nil || w.proxyServer.BaseURL() != first {
		t.Fatalf("restart moved the endpoint from %s", first)
	}
}

func TestProxyListenConfig(t *testing.T) {
	accountHome(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	w := proxyAccountWorkspace(t, nil)
	w.cfg.Proxy.Listen = addr
	w.startProxy()
	if w.proxyServer == nil || w.proxyServer.BaseURL() != "http://"+addr {
		t.Fatalf("proxy.listen %s not honoured", addr)
	}
}

// TestProxySwitchBareListsAccounts: bare ##proxy switch names the accounts it
// takes (active marked) and never prints a token.
func TestProxySwitchBareListsAccounts(t *testing.T) {
	accountHome(t)
	w := proxyAccountWorkspace(t, map[string]string{
		"CLAUDE_MAIN_OAUTH_TOKEN":   fixtureAccountA,
		"CLAUDE_SECOND_OAUTH_TOKEN": "fixture-account-b",
		"OPENAI_API_KEY":            "unrelated",
	})
	var out strings.Builder
	w.handleProxyCommand(&out, "pane-1", []string{"switch"})
	s := out.String()
	if !strings.Contains(s, "  main\n") || !strings.Contains(s, "  second\n") || !strings.Contains(s, "active: none") {
		t.Fatalf("bare switch, no active account:\n%s", s)
	}
	if strings.Contains(s, "OPENAI") || strings.Contains(s, fixtureAccountA) || strings.Contains(s, "usage:") {
		t.Fatalf("bare switch printed a non-account, a token or usage:\n%s", s)
	}

	out.Reset()
	w.handleProxyCommand(&out, "pane-1", []string{"switch", "second"})
	out.Reset()
	w.handleProxyCommand(&out, "pane-1", []string{"switch"})
	if s := out.String(); !strings.Contains(s, "* second") || !strings.Contains(s, "active: second") {
		t.Fatalf("bare switch after switch second:\n%s", s)
	}
}
