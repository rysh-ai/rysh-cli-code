// SPDX-License-Identifier: Apache-2.0

package agentcli

import (
	"strings"
	"testing"
)

// ADAPTERS-REST (design 016 H, ADE-G1): pi and fx are governed with their
// adapters, and the proxy line says how to turn each on, what it pins, and
// what still takes the CLI around the proxy. Without the adapter strict mode
// still refuses them. Muse and Kiro document no endpoint and stay ungoverned.
func TestPiAndFxProxyLinesNameTheirAdapters(t *testing.T) {
	want := map[string][]string{
		"pi": {"governed with the pi adapter", `[proxy] adapters = ["pi"]`, "PI_CODING_AGENT_DIR", "models.json", "/login", "strict mode refuses ##pi"},
		"fx": {"governed with the fx adapter", `[proxy] adapters = ["fx"]`, "FX_HOME", "FX_PROVIDER", "fx login", "--provider", "strict mode refuses ##fx"},
	}
	seen := 0
	for _, a := range Agents() {
		words, ok := want[a.Kind]
		if !ok {
			continue
		}
		seen++
		for _, w := range words {
			if !strings.Contains(a.Proxy, w) {
				t.Errorf("%s proxy line lacks %q: %q", a.Kind, w, a.Proxy)
			}
		}
		if strings.Contains(a.Proxy, "cannot govern") {
			t.Errorf("%s proxy line still says it cannot be governed: %q", a.Kind, a.Proxy)
		}
	}
	if seen != len(want) {
		t.Fatalf("found %d of %d agents", seen, len(want))
	}
}
