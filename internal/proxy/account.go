// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"net/http"
	"strings"
)

// ClaudeAccountSource returns the token of the active claude account
// (`##claude account use <name>`), read fresh on every call, and ok=false when
// no account is active.
type ClaudeAccountSource func() (token string, ok bool)

// claudeOAuthPrefix marks a Claude subscription OAuth access token (what
// `claude setup-token` prints, and what Claude Code sends as its bearer). An
// API key (sk-ant-api…) arrives in x-api-key and is never touched.
const claudeOAuthPrefix = "sk-ant-oat"

// SetClaudeAccountSource makes the anthropic dialect follow the active claude
// account: a request whose bearer is a subscription OAuth token is re-signed
// with the active account's token. Because the source is read per request, a
// `##claude account use <name>` moves every claude routed through the proxy to
// the new account on its next call — no claude restart. nil turns it off.
func (s *Server) SetClaudeAccountSource(src ClaudeAccountSource) {
	s.claudeAccount.Store(&src)
}

func (s *Server) claudeAccountSource() ClaudeAccountSource {
	if p, ok := s.claudeAccount.Load().(*ClaudeAccountSource); ok && p != nil {
		return *p
	}
	return nil
}

// FollowsClaudeAccount reports whether the proxy re-signs claude OAuth
// requests with the active claude account.
func (s *Server) FollowsClaudeAccount() bool { return s.claudeAccountSource() != nil }

// applyClaudeAccount swaps an incoming OAuth bearer for the active account's
// token. It changes nothing when no account is active, when the caller did not
// authenticate with an OAuth token (API-key callers keep their own key), or
// when the active token is not itself an OAuth token.
func (s *Server) applyClaudeAccount(req *http.Request) {
	src := s.claudeAccountSource()
	if src == nil {
		return
	}
	auth := req.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer "+claudeOAuthPrefix) {
		return
	}
	token, ok := src()
	if !ok || !strings.HasPrefix(token, claudeOAuthPrefix) {
		return
	}
	req.Header.Set("Authorization", "Bearer "+token)
}
