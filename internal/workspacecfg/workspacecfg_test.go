// SPDX-License-Identifier: Apache-2.0

package workspacecfg

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// SC-E2 (0.2.21): .rysh/workspace.yaml and the env copy list. The copy is the security-lead item
// (out/surpass-e2-design.md decision 3): the owner's list only, from a trusted file only, regular files only,
// no symlinks, 0600, never overwrite, and every copied path must be git-ignored in the worktree.

func TestParse(t *testing.T) {
	c, err := Parse([]byte("setup: scripts/setup.sh\narchive: scripts/archive.sh\ncopy: [.env.local, config/dev.local.json]\nsandbox: default\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Setup != "scripts/setup.sh" || c.Archive != "scripts/archive.sh" || c.Sandbox != "default" {
		t.Fatalf("got %+v", c)
	}
	if strings.Join(c.Copy, ",") != ".env.local,config/dev.local.json" {
		t.Fatalf("copy %v", c.Copy)
	}
}

func TestParseEmptyIsNothing(t *testing.T) {
	c, err := Parse(nil)
	if err != nil || c.Setup != "" || len(c.Copy) != 0 || c.Sandbox != "" {
		t.Fatalf("got %+v, %v", c, err)
	}
}

func TestParseRefuses(t *testing.T) {
	for name, src := range map[string]string{
		"unknown key":     "setpu: x\n",
		"absolute copy":   "copy: [/etc/passwd]\n",
		"dotdot copy":     "copy: [../other/.env]\n",
		"dotdot inside":   "copy: [a/../../b]\n",
		"home copy":       "copy: [~/.aws/credentials]\n",
		"glob copy":       "copy: ['*.env']\n",
		"dot copy":        "copy: [.]\n",
		"empty copy":      "copy: ['']\n",
		"git dir":         "copy: [.git/config]\n",
		"newline setup":   "setup: \"a\\nb\"\n",
		"setup with args": "setup: scripts/setup.sh --fast\n",
		"setup command":   "setup: npm install\n",
		"setup option":    "setup: -x.sh\n",
		"setup abs":       "setup: /bin/sh\n",
		"setup dotdot":    "setup: ../x.sh\n",
		"archive shell":   "archive: 'a.sh;rm'\n",
		"bad sandbox":     "sandbox: '../x'\n",
		"duplicate copy":  "copy: [.env, .env]\n",
		"backslash copy":  "copy: ['a\\b']\n",
		"too many copies": "copy: [" + strings.Repeat("a,", MaxCopy) + "b]\n",
	} {
		if _, err := Parse([]byte(src)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func repo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run(t, dir, "init", "-q")
	return dir
}

func run(t *testing.T, dir string, args ...string) {
	wintest.NeedTool(t, "git") // G10: the Windows host has no git; a stated skip, never a pass
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadAbsentFile(t *testing.T) {
	c, notes, err := Load(t.TempDir(), true)
	if err != nil || c.Setup != "" || len(notes) != 0 {
		t.Fatalf("got %+v %v %v", c, notes, err)
	}
}

func TestLoadUntrustedKeepsOnlySandbox(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, ".rysh", "workspace.yaml"), "setup: s.sh\narchive: a.sh\ncopy: [.env]\nsandbox: strict\n")
	c, notes, err := Load(root, false)
	if err != nil {
		t.Fatal(err)
	}
	if c.Setup != "" || c.Archive != "" || len(c.Copy) != 0 || c.Sandbox != "strict" {
		t.Fatalf("untrusted widened: %+v", c)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "not trusted") {
		t.Fatalf("notes %v", notes)
	}
	c, notes, err = Load(root, true)
	if err != nil || c.Setup != "s.sh" || len(c.Copy) != 1 || len(notes) != 0 {
		t.Fatalf("trusted: %+v %v %v", c, notes, err)
	}
}

func TestLoadRefusesSymlinkedFile(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "elsewhere.yaml"), "setup: s.sh\n")
	if err := os.MkdirAll(filepath.Join(root, ".rysh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "elsewhere.yaml"), filepath.Join(root, ".rysh", "workspace.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load(root, true); err == nil {
		t.Fatal("a symlinked workspace.yaml was read")
	}
}

// pair is a main checkout and a worktree-like directory that is its own git repo with the same .gitignore.
func pair(t *testing.T, ignore string) (root, wt string) {
	root, wt = repo(t), repo(t)
	write(t, filepath.Join(root, ".gitignore"), ignore)
	write(t, filepath.Join(wt, ".gitignore"), ignore)
	return root, wt
}

func reasons(rs []Refused) map[string]string {
	m := map[string]string{}
	for _, r := range rs {
		m[r.Path] = r.Reason
	}
	return m
}

func TestCopyEnvCopiesIgnoredRegularFiles(t *testing.T) {
	root, wt := pair(t, ".env.local\nconfig/*.local.json\n")
	write(t, filepath.Join(root, ".env.local"), "A=1\n")
	write(t, filepath.Join(root, "config", "dev.local.json"), "{}\n")
	copied, refused := CopyEnv(root, wt, []string{".env.local", "config/dev.local.json"})
	if len(refused) != 0 || len(copied) != 2 {
		t.Fatalf("copied %v refused %v", copied, refused)
	}
	if copied[0].Path != ".env.local" || copied[0].Bytes != 4 {
		t.Fatalf("copied[0] %+v", copied[0])
	}
	st, err := os.Stat(filepath.Join(wt, ".env.local"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("dest mode %v %v", st, err)
	}
	if b, _ := os.ReadFile(filepath.Join(wt, "config", "dev.local.json")); string(b) != "{}\n" {
		t.Fatalf("content %q", b)
	}
}

func TestCopyEnvRefusesNotIgnored(t *testing.T) {
	root, wt := pair(t, "")
	write(t, filepath.Join(root, ".env"), "A=1\n")
	copied, refused := CopyEnv(root, wt, []string{".env"})
	if len(copied) != 0 || !strings.Contains(reasons(refused)[".env"], "not git-ignored") {
		t.Fatalf("copied %v refused %v", copied, refused)
	}
	if _, err := os.Lstat(filepath.Join(wt, ".env")); !os.IsNotExist(err) {
		t.Fatal("a not-ignored file was left in the worktree")
	}
}

func TestCopyEnvRefusesSymlinkSource(t *testing.T) {
	root, wt := pair(t, ".env\n")
	write(t, filepath.Join(t.TempDir(), "x"), "secret")
	outside := filepath.Join(t.TempDir(), "creds")
	write(t, outside, "A=1\n")
	if err := os.Symlink(outside, filepath.Join(root, ".env")); err != nil {
		t.Fatal(err)
	}
	copied, refused := CopyEnv(root, wt, []string{".env"})
	if len(copied) != 0 || !strings.Contains(reasons(refused)[".env"], "not a regular file") {
		t.Fatalf("copied %v refused %v", copied, refused)
	}
}

func TestCopyEnvRefusesSymlinkedParent(t *testing.T) {
	root, wt := pair(t, "config/\n")
	elsewhere := t.TempDir()
	write(t, filepath.Join(elsewhere, "dev.json"), "{}")
	if err := os.Symlink(elsewhere, filepath.Join(root, "config")); err != nil {
		t.Fatal(err)
	}
	copied, refused := CopyEnv(root, wt, []string{"config/dev.json"})
	if len(copied) != 0 || !strings.Contains(reasons(refused)["config/dev.json"], "symlink") {
		t.Fatalf("source parent: copied %v refused %v", copied, refused)
	}

	root2, wt2 := pair(t, "out/\n")
	write(t, filepath.Join(root2, "out", "a.env"), "A=1\n")
	if err := os.Symlink(t.TempDir(), filepath.Join(wt2, "out")); err != nil {
		t.Fatal(err)
	}
	copied, refused = CopyEnv(root2, wt2, []string{"out/a.env"})
	if len(copied) != 0 || !strings.Contains(reasons(refused)["out/a.env"], "symlink") {
		t.Fatalf("dest parent: copied %v refused %v", copied, refused)
	}
}

func TestCopyEnvRefusesDirAndMissingAndTooBig(t *testing.T) {
	root, wt := pair(t, "d/\nbig\nmissing\n")
	if err := os.MkdirAll(filepath.Join(root, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "big"), make([]byte, MaxCopyBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	copied, refused := CopyEnv(root, wt, []string{"d", "big", "missing"})
	r := reasons(refused)
	if len(copied) != 0 || !strings.Contains(r["d"], "not a regular file") || !strings.Contains(r["big"], "larger than") || !strings.Contains(r["missing"], "not found") {
		t.Fatalf("copied %v refused %v", copied, refused)
	}
}

func TestCopyEnvKeepsExistingDest(t *testing.T) {
	root, wt := pair(t, ".env\n")
	write(t, filepath.Join(root, ".env"), "NEW=1\n")
	write(t, filepath.Join(wt, ".env"), "OLD=1\n")
	copied, refused := CopyEnv(root, wt, []string{".env"})
	if len(copied) != 0 || !strings.Contains(reasons(refused)[".env"], "already exists") {
		t.Fatalf("copied %v refused %v", copied, refused)
	}
	if b, _ := os.ReadFile(filepath.Join(wt, ".env")); string(b) != "OLD=1\n" {
		t.Fatalf("overwritten: %q", b)
	}
}

func TestCopyEnvRevalidatesEntries(t *testing.T) {
	// CopyEnv is the last stop: it re-checks entries even when a caller skipped Parse.
	root, wt := pair(t, "*\n")
	copied, refused := CopyEnv(root, wt, []string{"../x", "/etc/hosts", ".git/config"})
	if len(copied) != 0 || len(refused) != 3 {
		t.Fatalf("copied %v refused %v", copied, refused)
	}
}

func TestRemoveCopiedOnlyRegularFiles(t *testing.T) {
	_, wt := pair(t, ".env\nlink\n")
	write(t, filepath.Join(wt, ".env"), "A=1\n")
	target := filepath.Join(t.TempDir(), "keep")
	write(t, target, "keep")
	if err := os.Symlink(target, filepath.Join(wt, "link")); err != nil {
		t.Fatal(err)
	}
	refused := RemoveCopied(wt, []string{".env", "link", "gone"})
	if _, err := os.Lstat(filepath.Join(wt, ".env")); !os.IsNotExist(err) {
		t.Fatal(".env not removed")
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatal("symlink target touched")
	}
	if !strings.Contains(reasons(refused)["link"], "not a regular file") || len(refused) != 1 {
		t.Fatalf("refused %v", refused)
	}
}

func TestCheckScript(t *testing.T) {
	root := repo(t)
	write(t, filepath.Join(root, "scripts", "setup.sh"), "echo hi\n")
	write(t, filepath.Join(root, "untracked.sh"), "echo hi\n")
	if err := os.Symlink(filepath.Join(root, "scripts", "setup.sh"), filepath.Join(root, "link.sh")); err != nil {
		t.Fatal(err)
	}
	run(t, root, "add", "scripts/setup.sh", "link.sh")
	if err := CheckScript(root, "scripts/setup.sh"); err != nil {
		t.Fatalf("tracked regular script refused: %v", err)
	}
	for rel, want := range map[string]string{
		"untracked.sh": "not tracked",
		"link.sh":      "not a regular file",
		"missing.sh":   "not found",
		"../x.sh":      "not a plain relative path",
	} {
		if err := CheckScript(root, rel); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", rel, err, want)
		}
	}
}

// cli-core review F2: the line names the trusted copy in the main checkout by absolute path, so an agent that
// rewrites the worktree's copy after the check does not change what runs.
func TestScriptPathIsTheMainCheckoutCopy(t *testing.T) {
	if got := ScriptPath("/w/app", "scripts/setup.sh"); got != filepath.Join("/w/app", "scripts", "setup.sh") {
		t.Fatalf("got %s", got)
	}
}

func TestCopyEnvRefusesPathTrackedInWorktree(t *testing.T) {
	// A tracked file is committed whatever .gitignore says, so it is never a copy destination.
	root, wt := pair(t, ".env\n")
	write(t, filepath.Join(root, ".env"), "A=1\n")
	write(t, filepath.Join(wt, "x"), "")
	run(t, wt, "add", "-f", "x")
	if err := os.Remove(filepath.Join(wt, "x")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(wt, ".gitignore"), ".env\nx\n")
	copied, refused := CopyEnv(root, wt, []string{"x"})
	if len(copied) != 0 || len(refused) != 1 {
		t.Fatalf("copied %v refused %v", copied, refused)
	}
	write(t, filepath.Join(root, "x"), "A=1\n")
	copied, refused = CopyEnv(root, wt, []string{"x"})
	if len(copied) != 0 || !strings.Contains(reasons(refused)["x"], "not git-ignored") {
		t.Fatalf("tracked path copied: %v %v", copied, refused)
	}
}
