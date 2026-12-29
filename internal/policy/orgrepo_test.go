// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// orgRepo is a git repository whose first commit's policy.yaml denies
// "rm -rf *" and whose second (HEAD) denies nothing.
func orgRepo(t *testing.T) (dir, first, second string) {
	t.Helper()
	dir = t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "HOME="+dir)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	write := func(body string) {
		if err := os.WriteFile(filepath.Join(dir, FileName), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		git("add", FileName)
		git("commit", "-q", "-m", "policy")
	}
	write("bash:\n  deny: [\"rm -rf *\"]\n")
	first = git("rev-parse", "HEAD")
	write("bash:\n  deny: []\n")
	second = git("rev-parse", "HEAD")
	return dir, first, second
}

// The org policy is the file at the pinned commit, not at HEAD: a later
// commit to the org repository changes nothing until the pin moves.
func TestOrgRepoReadsThePinnedCommit(t *testing.T) {
	dir, first, second := orgRepo(t)
	p := LoadOrg(PinnedOrgSource(dir, first, "", false))
	if p == nil || p.Err != nil {
		t.Fatalf("pinned first: %+v", p)
	}
	if len(p.BashDeny) != 1 || p.BashDeny[0] != "rm -rf *" {
		t.Fatalf("pinned first: bash.deny = %v, want the first commit's rule", p.BashDeny)
	}
	if q := LoadOrg(PinnedOrgSource(dir, second, FileName, false)); q == nil || q.Err != nil || len(q.BashDeny) != 0 {
		t.Fatalf("pinned second: %+v", q)
	}
}

// Every way the pin cannot be read fails closed: the org policy carries an
// error, so nothing runs ungoverned.
func TestOrgRepoFailsClosed(t *testing.T) {
	dir, first, _ := orgRepo(t)
	for name, src := range map[string]string{
		"short sha":         PinnedOrgSource(dir, first[:12], "", false),
		"branch name":       PinnedOrgSource(dir, "master", "", false),
		"unknown commit":    PinnedOrgSource(dir, strings.Repeat("0", 40), "", false),
		"no such file":      PinnedOrgSource(dir, first, "org.yaml", false),
		"path climbs out":   PinnedOrgSource(dir, first, "../policy.yaml", false),
		"absolute path":     PinnedOrgSource(dir, first, "/policy.yaml", false),
		"relative repo":     PinnedOrgSource("org-repo", first, "", false),
		"not a repo":        PinnedOrgSource(t.TempDir(), first, "", false),
		"org_file also set": PinnedOrgSource(dir, first, "", true),
	} {
		p := LoadOrg(src)
		if p == nil || p.Err == nil {
			t.Errorf("%s: org policy %+v, want an error", name, p)
		}
	}
}

// A replace ref in the clone cannot swap the pinned commit's content.
func TestOrgRepoIgnoresReplaceRefs(t *testing.T) {
	dir, first, second := orgRepo(t)
	cmd := exec.Command("git", "-C", dir, "replace", first, second)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "HOME="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git replace: %v\n%s", err, out)
	}
	p := LoadOrg(PinnedOrgSource(dir, first, "", false))
	if p == nil || p.Err != nil || len(p.BashDeny) != 1 {
		t.Fatalf("pinned first under a replace ref: %+v, want the first commit's rule", p)
	}
}
