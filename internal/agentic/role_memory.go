// SPDX-License-Identifier: Apache-2.0

package agentic

import (
	"log/slog"

	"github.com/rysh-ai/rysh-cli-code/internal/memory"
)

// roleMemoryMax bounds the remembered entries added to a role's prompt.
const roleMemoryMax = 4096

// AppendRoleMemory adds a role's remembered entries to its system prompt, so
// they survive restarts. A nil or empty store leaves the prompt as it is.
func AppendRoleMemory(sp string, st *memory.Store, known []string) string {
	if st == nil {
		return sp
	}
	entries, err := st.List(known)
	if err != nil {
		slog.Warn("role memory unreadable; prompt without it", "err", err)
		return sp
	}
	block := memory.InjectionBlock(entries, roleMemoryMax)
	if block == "" {
		return sp
	}
	return sp + "\n\n" + block
}
