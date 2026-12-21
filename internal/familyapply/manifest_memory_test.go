// SPDX-License-Identifier: Apache-2.0

package familyapply

import (
	"strings"
	"testing"
)

// MEM-HOSTED (design 128 section 12): an avatar marked memory holds the
// remember tool beside its kind's tools.
func TestAvatarToolsMemory(t *testing.T) {
	plain := AvatarTools(Avatar{ID: "a", Name: "A", Kind: "work"})
	if strings.Join(plain, ",") != strings.Join(ToolsFor("work"), ",") {
		t.Errorf("no memory: %v, want %v", plain, ToolsFor("work"))
	}
	mem := AvatarTools(Avatar{ID: "a", Name: "A", Kind: "work", Memory: true})
	if strings.Join(mem, ",") != strings.Join(append(ToolsFor("work"), "remember"), ",") {
		t.Errorf("memory: %v, want the kind's tools and remember", mem)
	}
}
