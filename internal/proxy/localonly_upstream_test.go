// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// E9-3: the proxy never forwards to a first-party gateway in local-only mode.
func TestLocalOnlyProxyRefusesAFirstPartyUpstream(t *testing.T) {
	t.Setenv(localonly.EnvVar, "1")
	s := &Server{}
	r := httptest.NewRequest("POST", "http://127.0.0.1/anthropic/p1/v1/messages", strings.NewReader("{}"))
	if _, err := s.buildUpstreamRequest(r, lookupDialect("anthropic"), upstreamTarget{URL: "https://rysh.ai/anthropic"}, []byte("{}"), "v1/messages", ""); err == nil || !strings.Contains(err.Error(), "local-only") {
		t.Errorf("first-party upstream: %v", err)
	}
	if _, err := s.buildUpstreamRequest(r, lookupDialect("anthropic"), upstreamTarget{URL: "https://api.anthropic.com"}, []byte("{}"), "v1/messages", ""); err != nil {
		t.Errorf("vendor upstream refused: %v", err)
	}
}
