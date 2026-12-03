// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"errors"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/session"
)

// boat-api 11-15: rysh-server matches the exact text 'session "work" not
// found' (C6c) and asks for a stable code. A missing session is a
// SessionNotFoundError whose text is unchanged.
func TestMissingSessionIsTypedAndKeepsItsText(t *testing.T) {
	store, err := session.NewStore(config.Config{SessionDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = resolveSession(store, "work")
	var nf *SessionNotFoundError
	if !errors.As(err, &nf) || nf.Name != "work" {
		t.Fatalf("err %v is not a SessionNotFoundError", err)
	}
	if err.Error() != `session "work" not found` {
		t.Fatalf("the text changed: %q", err.Error())
	}
}
