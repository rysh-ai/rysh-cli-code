// SPDX-License-Identifier: Apache-2.0

package hosted

import (
	"reflect"
	"strings"
	"testing"
)

// LK option (b) (boat-api, security-lead ledger 394): a Boat sandbox does not
// take the user's model key on v1 create; the server refuses llm_api_key
// there. The client has no field that could send it. (##hosted and rysh run
// --hosted are unchanged: they keep passing the key, which the docs say.)
func TestSandboxCreateCannotSendAModelKey(t *testing.T) {
	ty := reflect.TypeOf(SandboxCreateOptions{})
	for i := 0; i < ty.NumField(); i++ {
		name, _, _ := strings.Cut(ty.Field(i).Tag.Get("json"), ",")
		if name == "llm_api_key" {
			t.Fatalf("SandboxCreateOptions.%s still marshals as llm_api_key", ty.Field(i).Name)
		}
	}
}
