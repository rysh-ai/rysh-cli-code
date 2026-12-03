// SPDX-License-Identifier: Apache-2.0

package tui

import (
	"os"
	"strings"
	"testing"

	msgpkg "github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// C6 (sprint 0.2.18, cli-core condition 3): a request answered elsewhere (an interrupt withdraws it as a refusal
// under its id) closes the TUI's open dialog for THAT id only, so nobody answers a dead request.
func TestTUIClosesTheDialogOfARequestAnsweredElsewhere(t *testing.T) {
	m, _, _ := questionModel(t, msgpkg.ApprovalTypeDestructive) // dialog open for req-q
	m.approvalResolvedCh = make(chan approvalResolvedMsg, 1)
	mm, _ := m.Update(approvalResolvedMsg{PaneID: "p1", RequestID: "other", Reason: "withdrawn: interrupted"})
	if got := mm.(Model); got.mode != modeApproval || got.pendingApproval == nil {
		t.Fatalf("a different id closed the dialog: mode %q", got.mode)
	}
	mm, cmd := mm.(Model).Update(approvalResolvedMsg{PaneID: "p1", RequestID: "req-q", Reason: "withdrawn: interrupted"})
	got := mm.(Model)
	if got.pendingApproval != nil || got.mode != modeNormal || got.approvalPaneID != "" {
		t.Fatalf("dialog still open after its request was answered elsewhere: mode %q pending %v", got.mode, got.pendingApproval)
	}
	if cmd == nil {
		t.Fatal("no command re-arms the listeners after the dialog closed")
	}
}

func TestTUIInitListensForResolvedApprovals(t *testing.T) {
	wintest.NeedSourceTree(t) // reads repository files
	b, err := os.ReadFile("model.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(b)
	i := strings.Index(body, "func (m Model) Init() tea.Cmd {")
	end := strings.Index(body[i:], "\n}")
	if i < 0 || !strings.Contains(body[i:i+end], "listenApprovalResolved()") {
		t.Error("Init does not arm listenApprovalResolved: a dialog answered elsewhere would stay open")
	}
}
