// SPDX-License-Identifier: Apache-2.0

package approvals

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

func useFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "approvals.json")
	prev := File
	File = func() string { return p }
	t.Cleanup(func() { File = prev })
	return p
}

// A key made before the project's .rysh/ exists matches one made after.
func TestStoreKeyStableAcrossCreation(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(root, ".rysh", "mcp.json")
	before, err := StoreKey(store)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(store), 0o755); err != nil {
		t.Fatal(err)
	}
	after, _ := StoreKey(store)
	if before != after {
		t.Fatalf("key changed when .rysh/ was created: %q vs %q", before, after)
	}
}

func TestRecordCheckForget(t *testing.T) {
	path := useFile(t)
	store := filepath.Join(t.TempDir(), ".rysh", "mcp.json")
	if ok, why := Check("mcp", store, "a", "h1", "##mcp approve a"); ok || !strings.Contains(why, "##mcp approve a") {
		t.Fatalf("unapproved: ok=%v why=%q", ok, why)
	}
	if err := Record("mcp", store, "a", "h1"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := Check("mcp", store, "a", "h1", ""); !ok {
		t.Fatal("recorded approval not found")
	}
	if ok, why := Check("mcp", store, "a", "h2", "x"); ok || !strings.Contains(why, "changed") {
		t.Fatalf("changed hash: ok=%v why=%q", ok, why)
	}
	if ok, _ := Check("integration", store, "a", "h1", ""); ok {
		t.Fatal("an approval of one kind counted for another")
	}
	if ok, _ := Check("mcp", filepath.Join(t.TempDir(), ".rysh", "mcp.json"), "a", "h1", ""); ok {
		t.Fatal("an approval for one project counted for another")
	}
	if fi, err := os.Stat(path); err != nil || wintest.PermDiffers(t, fi.Mode(), 0o600) {
		t.Errorf("approvals file mode: %v %v; want 0600", fi, err)
	}
	if runtime.GOOS == "windows" {
		if err := privfile.Check(path); err != nil {
			t.Errorf("approvals file not owner-only: %v", err)
		}
	}
	if err := Forget("mcp", store, "a"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := Check("mcp", store, "a", "h1", ""); ok {
		t.Fatal("forgotten approval still counts")
	}
}

func TestNoUserStateFailsClosed(t *testing.T) {
	prev := File
	File = func() string { return "" }
	t.Cleanup(func() { File = prev })
	if err := Record("mcp", "/x/.rysh/mcp.json", "a", "h"); err == nil {
		t.Fatal("record with no user state must fail")
	}
	if ok, _ := Check("mcp", "/x/.rysh/mcp.json", "a", "h", ""); ok {
		t.Fatal("check with no user state must not trust")
	}
}

// WT-5: an approvals file inside the workspace a record is for could ship
// with the repository; it is refused for checks and records alike.
func TestApprovalsFileInsideWorkspaceRefused(t *testing.T) {
	ws := t.TempDir()
	store := filepath.Join(ws, ".rysh", "mcp.json")
	prev := File
	File = func() string { return filepath.Join(ws, "approvals.json") }
	t.Cleanup(func() { File = prev })
	if err := Record("mcp", store, "a", "h"); err == nil {
		t.Fatal("recording into an approvals file inside the workspace must fail")
	}
	if err := os.WriteFile(filepath.Join(ws, "approvals.json"), []byte(`[{"kind":"mcp","store":"`+store+`","name":"a","hash":"h"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, why := Check("mcp", store, "a", "h", "##mcp approve a"); ok || !strings.Contains(why, "inside") {
		t.Fatalf("an approvals file inside the workspace was trusted: ok=%v why=%q", ok, why)
	}
}

// WT-5a: rysh started from the home directory has ~/.rysh as its workspace
// .rysh — the user's own state, where the approvals file lives. That is not
// a repository tree, so records and checks work there.
func TestApprovalsWorkspaceAtHomeIsTheUsersOwn(t *testing.T) {
	home := t.TempDir()
	wintest.SetHome(t, home) // os.UserHomeDir reads USERPROFILE on Windows (G10)
	prev := File
	File = func() string { return filepath.Join(home, ".rysh", "approvals.json") }
	t.Cleanup(func() { File = prev })
	store := filepath.Join(home, ".rysh", "mcp.json")
	if err := Record("mcp", store, "a", "h"); err != nil {
		t.Fatalf("record for a workspace at HOME: %v", err)
	}
	if ok, why := Check("mcp", store, "a", "h", "##mcp approve a"); !ok {
		t.Fatalf("check for a workspace at HOME: %q", why)
	}
	// A repository under HOME is still refused when the file is inside it.
	repo := filepath.Join(home, "src", "repo")
	File = func() string { return filepath.Join(repo, "approvals.json") }
	if err := Record("mcp", filepath.Join(repo, ".rysh", "mcp.json"), "a", "h"); err == nil {
		t.Fatal("an approvals file inside a repository under HOME must be refused")
	}
}
