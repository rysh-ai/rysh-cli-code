// SPDX-License-Identifier: Apache-2.0

package actors

import "testing"

// ARCH (0.2.22): an archived pane keeps its claude.session_id; the restore
// sweep must not bring its agent back until it is unarchived.
func TestArchivedPaneIsNotResumed(t *testing.T) {
	p := ansaPane{ID: "p1", Meta: map[string]string{metaAgentNative: "claude", metaClaudeSessionID: "0b6b5c1e-2f3a-4d5e-8f90-123456789abc"}}
	if !resumableAgentPane(p) {
		t.Fatal("precondition: a native claude pane is resumable")
	}
	p.Meta[metaPaneArchived] = "2026-11-22T18:00:00Z"
	if resumableAgentPane(p) {
		t.Fatal("an archived pane was resumable")
	}
}
