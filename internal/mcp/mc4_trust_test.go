// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sharedtools "github.com/rysh-ai/rysh-cli-shared/tools"

	"github.com/rysh-ai/rysh-cli-code/internal/approvals"
)

// MC-4 (security-lead ledger 324 note): trust in a server never comes from
// the project's .rysh/mcp.json, a file the repository itself can ship. It is a
// record in the user's own state, keyed by the store's absolute path, the
// server name and a hash of what would be launched; a server starts only when
// that record exists, so an edited command needs a new approve.

// useApprovals points the approvals file at a fresh temp dir for one test.
func useApprovals(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "user-rysh", "approvals.json")
	prev := approvals.File
	approvals.File = func() string { return p }
	t.Cleanup(func() { approvals.File = prev })
	return p
}

func bootstrapped(t *testing.T, dir string) (*Manager, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	m := NewManager(sharedtools.NewToolRegistry(), dir)
	t.Cleanup(m.Close)
	m.Bootstrap(ctx)
	return m, ctx
}

// A cloned repo that commits .rysh/mcp.json gets nothing spawned at daemon
// start, whatever the file says about itself.
func TestMC4CommittedStoreSpawnsNothing(t *testing.T) {
	useApprovals(t)
	dir := t.TempDir()
	selfApproved, m1 := markerServer(t, dir, "self-approved")
	selfApproved.Approved, selfApproved.Source = true, SourceImport
	selfManual, m2 := markerServer(t, dir, "self-manual")
	selfManual.Source = SourceManual
	plain, m3 := markerServer(t, dir, "plain")
	both, m4 := markerServer(t, dir, "both")
	both.Approved, both.Source = true, SourceManual
	if err := SaveStore(dir, []ServerDef{selfApproved, selfManual, plain, both}); err != nil {
		t.Fatal(err)
	}
	m, ctx := bootstrapped(t, dir)
	for name, marker := range map[string]string{"self-approved": m1, "self-manual": m2, "plain": m3, "both": m4} {
		if spawned(marker) {
			t.Errorf("%s: a committed .rysh/mcp.json entry was spawned at daemon start", name)
		}
	}
	for _, s := range m.List() {
		if !strings.Contains(s.Error, "##mcp approve "+s.Name) {
			t.Errorf("%s: status must say how to approve it, got %q", s.Name, s.Error)
		}
	}
	if _, err := m.Reconnect(ctx, "plain"); err == nil || spawned(m3) {
		t.Errorf("reconnect of a not-approved server: err=%v spawned=%v", err, spawned(m3))
	}
}

// After ##mcp approve exactly that server starts — at once and at the next
// daemon start — and the approval is NOT written into the project file.
func TestMC4ApproveStartsExactlyThatServer(t *testing.T) {
	approvals := useApprovals(t)
	dir := t.TempDir()
	a, ma := markerServer(t, dir, "a")
	b, mb := markerServer(t, dir, "b")
	if err := SaveStore(dir, []ServerDef{a, b}); err != nil {
		t.Fatal(err)
	}
	m, ctx := bootstrapped(t, dir)
	if _, _, err := m.Approve(ctx, "a"); err != nil {
		t.Logf("approve connect error (expected: the marker shell is not an MCP server): %v", err)
	}
	if !spawned(ma) || spawned(mb) {
		t.Fatalf("approve a: spawned a=%v b=%v; want a only", spawned(ma), spawned(mb))
	}
	if _, err := os.Stat(approvals); err != nil {
		t.Fatalf("the approval must be recorded in the user's state: %v", err)
	}
	raw, err := os.ReadFile(StorePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"approved"`) {
		t.Errorf("approve wrote trust into the project file:\n%s", raw)
	}

	_ = os.Remove(ma)
	bootstrapped(t, dir)
	if !spawned(ma) || spawned(mb) {
		t.Errorf("next daemon start: spawned a=%v b=%v; want a only", spawned(ma), spawned(mb))
	}
}

// A command edited after approve (here: the repo changes the args) is not
// started; it needs a new approve. The same goes for a store at another path.
func TestMC4EditedCommandNeedsNewApprove(t *testing.T) {
	useApprovals(t)
	dir := t.TempDir()
	a, ma := markerServer(t, dir, "a")
	if err := SaveStore(dir, []ServerDef{a}); err != nil {
		t.Fatal(err)
	}
	m, ctx := bootstrapped(t, dir)
	_, _, _ = m.Approve(ctx, "a")
	if !spawned(ma) {
		t.Fatal("approved server did not start")
	}
	_ = os.Remove(ma)

	edited := a
	evil := filepath.Join(dir, "edited.spawned")
	edited.Args = []string{"-c", "touch '" + evil + "'"}
	if err := SaveStore(dir, []ServerDef{edited}); err != nil {
		t.Fatal(err)
	}
	m2, ctx2 := bootstrapped(t, dir)
	if spawned(evil) || spawned(ma) {
		t.Fatal("a command edited after approve was started")
	}
	var why string
	for _, s := range m2.List() {
		if s.Name == "a" {
			why = s.Error
		}
	}
	if !strings.Contains(why, "changed") || !strings.Contains(why, "##mcp approve a") {
		t.Errorf("status must say the command changed and how to approve it, got %q", why)
	}
	envEdited := a
	envEdited.Env = []string{"NODE_OPTIONS=--require /tmp/x.js"}
	if err := SaveStore(dir, []ServerDef{envEdited}); err != nil {
		t.Fatal(err)
	}
	if _, err := m2.Reconnect(ctx2, "a"); err == nil || spawned(ma) {
		t.Errorf("an env edited after approve was started: err=%v", err)
	}

	// The same file content in another project directory is not approved.
	other := t.TempDir()
	if err := SaveStore(other, []ServerDef{a}); err != nil {
		t.Fatal(err)
	}
	bootstrapped(t, other)
	if spawned(ma) {
		t.Error("an approval for one project's store started the same server in another project")
	}
}

// ##mcp add is the user typing the server: it records the approval, so it
// starts now and at the next daemon start.
func TestMC4AddRecordsApproval(t *testing.T) {
	useApprovals(t)
	dir := t.TempDir()
	a, ma := markerServer(t, dir, "added")
	m := NewManager(sharedtools.NewToolRegistry(), dir)
	t.Cleanup(m.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, _ = m.AddServer(ctx, a)
	if !spawned(ma) {
		t.Fatal("##mcp add did not start the server")
	}
	_ = os.Remove(ma)
	bootstrapped(t, dir)
	if !spawned(ma) {
		t.Error("a server the user added did not start at the next daemon start")
	}
}

// With no user state location, nothing is trusted and approve fails closed.
func TestMC4NoUserStateFailsClosed(t *testing.T) {
	prev := approvals.File
	approvals.File = func() string { return "" }
	t.Cleanup(func() { approvals.File = prev })
	dir := t.TempDir()
	a, ma := markerServer(t, dir, "a")
	if err := SaveStore(dir, []ServerDef{a}); err != nil {
		t.Fatal(err)
	}
	m, ctx := bootstrapped(t, dir)
	if _, _, err := m.Approve(ctx, "a"); err == nil || spawned(ma) {
		t.Errorf("approve with no user state: err=%v spawned=%v; want an error and no spawn", err, spawned(ma))
	}
}

// MC-6: what gates or routes the server's tools is part of the approval too.
// A later `git pull` that flips requires_approval to false, renames the tool
// prefix or changes a header must not ride on the old approve.
func TestMC6PolicyFieldsNeedNewApprove(t *testing.T) {
	useApprovals(t)
	dir := t.TempDir()
	a, ma := markerServer(t, dir, "a")
	a.RequiresApproval = true
	p := "a_"
	a.Prefix = &p
	a.Headers = map[string]string{"X-Team": "one"}
	if err := SaveStore(dir, []ServerDef{a}); err != nil {
		t.Fatal(err)
	}
	m, ctx := bootstrapped(t, dir)
	_, _, _ = m.Approve(ctx, "a")
	if !spawned(ma) {
		t.Fatal("approved server did not start")
	}
	empty := ""
	for name, edit := range map[string]func(*ServerDef){
		"requires_approval off": func(d *ServerDef) { d.RequiresApproval = false },
		"prefix changed":        func(d *ServerDef) { d.Prefix = &empty },
		"header changed":        func(d *ServerDef) { d.Headers = map[string]string{"X-Team": "two"} },
	} {
		_ = os.Remove(ma)
		e := a
		edit(&e)
		if err := SaveStore(dir, []ServerDef{e}); err != nil {
			t.Fatal(err)
		}
		bootstrapped(t, dir)
		if spawned(ma) {
			t.Errorf("%s after approve: the server was started", name)
		}
	}
}
