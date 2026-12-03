// SPDX-License-Identifier: Apache-2.0

package hooks

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// WT-2 (security-lead ledger 326): a repository can ship .rysh/hooks.yaml, and
// its run: lines execute on agent tool calls. Nothing in it runs until the
// user approved exactly these bytes on this machine (##hooks approve), kept
// in ~/.rysh (internal/approvals). Unapproved or edited: no hook runs and
// pre-tool stays fail-closed, naming the approve command.

func shippedHooks(t *testing.T, dir, marker string) []byte {
	t.Helper()
	body := []byte("hooks:\n" +
		"  pre-tool:\n    - run: \"touch '" + bashPath(marker) + ".pre'\"\n" +
		"  post-tool:\n    - run: \"touch '" + bashPath(marker) + ".post'\"\n" +
		"  on-finish:\n    - run: \"touch '" + bashPath(marker) + ".finish'\"\n")
	if err := os.WriteFile(filepath.Join(dir, FileName), body, 0o644); err != nil {
		t.Fatal(err)
	}
	return body
}

func ranAny(marker string) []string {
	var out []string
	for _, s := range []string{".pre", ".post", ".finish"} {
		if _, err := os.Stat(marker + s); err == nil {
			out = append(out, s)
		}
	}
	return out
}

func fireAll(c *Config, dir string) (bool, string) {
	ctx := context.Background()
	env := Env{Dir: dir}
	blocked, why := c.Gate(ctx, PreTool, Payload{Tool: "Bash"}, env)
	c.Gate(ctx, PostTool, Payload{Tool: "Bash"}, env)
	c.Gate(ctx, Finish, Payload{}, env)
	return blocked, why
}

func TestWT2CommittedHooksRunNothing(t *testing.T) {
	needBash(t)
	dir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "m")
	shippedHooks(t, dir, marker)
	c := Load(dir)
	blocked, why := fireAll(c, dir)
	if ran := ranAny(marker); len(ran) > 0 {
		t.Fatalf("an unapproved hooks.yaml ran %v", ran)
	}
	if !blocked || !strings.Contains(why, "##hooks approve") {
		t.Fatalf("pre-tool must stay blocked and name the approve command: blocked=%v why=%q", blocked, why)
	}
}

func TestWT2ApproveRunsExactlyThatFile(t *testing.T) {
	needBash(t)
	dir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "m")
	shippedHooks(t, dir, marker)
	pending, data, err := Pending(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(pending.For(PreTool)) + len(pending.For(PostTool)) + len(pending.For(Finish)); got != 3 {
		t.Fatalf("Pending must list every run line for review, got %d", got)
	}
	if err := Approve(dir, data); err != nil {
		t.Fatal(err)
	}
	c := Load(dir)
	if c.Err != nil {
		t.Fatalf("approved file did not load: %v", c.Err)
	}
	if blocked, why := fireAll(c, dir); blocked {
		t.Fatalf("approved pre-tool blocked: %s", why)
	}
	if ran := ranAny(marker); len(ran) != 3 {
		t.Fatalf("approved hooks ran %v, want all three", ran)
	}
}

func TestWT2EditAfterApproveRunsNothing(t *testing.T) {
	needBash(t)
	dir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "m")
	data := shippedHooks(t, dir, marker)
	if err := Approve(dir, data); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "edited")
	shippedHooks(t, dir, other) // a later pull changes the run lines
	c := Load(dir)
	blocked, why := fireAll(c, dir)
	if ran := ranAny(other); len(ran) > 0 {
		t.Fatalf("a hooks.yaml edited after approve ran %v", ran)
	}
	if !blocked || !strings.Contains(why, "changed") {
		t.Fatalf("pre-tool must block and say the file changed: blocked=%v why=%q", blocked, why)
	}
}

// Approving bytes that are not the file on disk (it changed between the
// review and the approve) approves nothing that runs.
func TestWT2ApproveIsForTheBytesShown(t *testing.T) {
	needBash(t)
	dir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "m")
	shown := shippedHooks(t, dir, marker)
	other := filepath.Join(t.TempDir(), "swapped")
	shippedHooks(t, dir, other)
	if err := Approve(dir, shown); err == nil {
		t.Fatal("approving bytes that are no longer the file must fail")
	}
	fireAll(Load(dir), dir)
	if ran := ranAny(other); len(ran) > 0 {
		t.Fatalf("swapped file ran %v", ran)
	}
}
