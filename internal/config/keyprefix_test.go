// SPDX-License-Identifier: Apache-2.0

package config

import (
	"strings"
	"testing"
)

// API key product prefix (server-core 12-23, rule 0k): rysh_, aip_ (aipod.run)
// and cpx_ (corpex.cloud) are all workspace keys; nothing else is.
func TestProductKeyPrefixes(t *testing.T) {
	for _, p := range []string{"rysh_", "aip_", "cpx_"} {
		if !IsProductKey(p + "abcdef") {
			t.Errorf("IsProductKey(%sabcdef) = false, want true", p)
		}
		if !LooksLikeProductKey("  " + strings.ToUpper(p) + "ABCDEF ") {
			t.Errorf("LooksLikeProductKey(upper %s) = false, want true", p)
		}
	}
	for _, s := range []string{"", "sk-live-abc", "aip", "cpx-abc", "xrysh_abc", "AIP_abc"} {
		if IsProductKey(s) {
			t.Errorf("IsProductKey(%q) = true, want false", s)
		}
	}
}

// The company binding takes a key minted on any product site.
func TestReadCompanyBindingTakesEveryProductKey(t *testing.T) {
	for _, k := range []string{"aip_abcdef", "cpx_abcdef"} {
		body := strings.Replace(goodBinding, "rysh_abcdef", k, 1)
		b, err := ReadCompanyBinding(writeBinding(t, body), false)
		if err != nil || b.APIKey != k {
			t.Errorf("%s: ReadCompanyBinding err %v", k[:4], err)
		}
	}
}
