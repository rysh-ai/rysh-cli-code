// SPDX-License-Identifier: Apache-2.0

package familyclient_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/familyclient"
)

// hm-order-010 M4: the texts a user sees say "mates", never "family".
func TestUserTextSaysMates(t *testing.T) {
	var empty bytes.Buffer
	familyclient.FormatFamilies(&empty, nil)
	texts := map[string]string{"empty ls": empty.String()}
	if _, err := familyclient.ResolveFamily(nil, "x"); err != nil {
		texts["resolve"] = err.Error()
	}
	for _, raw := range []string{"", "ftp://srv.example", "https://u@srv.example", "http://srv.example"} {
		if err := familyclient.ValidateServer(raw); err != nil {
			texts["server "+raw] = err.Error()
		}
	}
	texts["401"] = (&familyclient.APIError{Status: 401, Code: "unauthorized"}).Error()
	texts["402"] = (&familyclient.APIError{Status: 402, Code: "payment_required"}).Error()
	texts["socket"] = familyclient.ErrSocketGone.Error()
	for name, s := range texts {
		if strings.Contains(strings.ToLower(s), "famil") {
			t.Errorf("%s says family: %q", name, s)
		}
	}
	if !strings.Contains(texts["empty ls"], "no mates yet") {
		t.Errorf("empty ls = %q", texts["empty ls"])
	}
	if !strings.Contains(texts["resolve"], "no mates group matches") {
		t.Errorf("resolve = %q", texts["resolve"])
	}
	if !strings.Contains(texts["401"], "rysh mates login") {
		t.Errorf("401 = %q", texts["401"])
	}
}
