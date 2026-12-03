// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// E9-3: with local-only on, a provider whose endpoint is rysh's own gateway is
// refused before any request; a vendor endpoint is untouched.
func TestLocalOnlyRefusesAFirstPartyProviderEndpoint(t *testing.T) {
	t.Setenv(localonly.EnvVar, "1")
	for _, c := range []config.Config{
		{APIURL: "https://rysh.ai/anthropic", APIKey: "synthetic"},
		{ProviderName: "openai", APIURL: "https://api.letchat.ai/v1", APIKey: "synthetic"},
	} {
		p := NewAgenticProvider(c)
		if _, err := p.Complete(context.Background(), "hi"); err == nil || !strings.Contains(err.Error(), "local-only") {
			t.Errorf("%s/%s: Complete = %v", c.ProviderName, c.APIURL, err)
		}
		if _, err := p.CompleteWithTools(context.Background(), nil, nil, ""); err == nil || !strings.Contains(err.Error(), "local-only") {
			t.Errorf("%s/%s: CompleteWithTools = %v", c.ProviderName, c.APIURL, err)
		}
	}
	if _, ok := NewAgenticProvider(config.Config{APIURL: "https://api.anthropic.com"}).(*refusedProvider); ok {
		t.Error("a vendor endpoint was refused")
	}
}
