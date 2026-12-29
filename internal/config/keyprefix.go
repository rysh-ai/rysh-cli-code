// SPDX-License-Identifier: Apache-2.0

package config

import "strings"

// ProductKeyPrefixes start a workspace API key a rysh server mints, one per
// product site: rysh.ai, aipod.run, corpex.cloud (server-core 12-23). A new
// product is one more entry here. The connect code (rysh_ct_) is not a key.
var ProductKeyPrefixes = []string{"rysh_", "aip_", "cpx_"}

// IsProductKey reports whether key, as stored, starts with a product key
// prefix (keys are minted lower case).
func IsProductKey(key string) bool {
	for _, p := range ProductKeyPrefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

// LooksLikeProductKey is IsProductKey after trimming and lower-casing: for
// refusing anything that could be a key where none may appear.
func LooksLikeProductKey(s string) bool {
	return IsProductKey(strings.ToLower(strings.TrimSpace(s)))
}
