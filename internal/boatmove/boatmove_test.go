// SPDX-License-Identifier: Apache-2.0

package boatmove

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

const sid = "0f8b7c1e-2a3d-4e5f-8a9b-0c1d2e3f4a5b"

func run(t *testing.T, dir string, args ...string) {
	wintest.NeedTool(t, "git") // G10: the Windows host has no git; a stated skip, never a pass
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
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

// fixture: a repo with tracked, untracked, ignored and secret-looking files,
// an in-tree symlink, one out of the tree, and a claude transcript.
func fixture(t *testing.T) (repo, projects string) {
	t.Helper()
	repo = t.TempDir()
	run(t, repo, "init", "-q")
	write(t, filepath.Join(repo, "main.go"), "package main\n")
	write(t, filepath.Join(repo, "docs/readme.md"), "# hi\n")
	write(t, filepath.Join(repo, ".gitignore"), "build/\n")
	write(t, filepath.Join(repo, "build/out.bin"), "ignored")
	write(t, filepath.Join(repo, ".env"), "TOKEN=FAKE-not-a-secret")
	write(t, filepath.Join(repo, "deploy/key.pem"), "FAKE")
	write(t, filepath.Join(repo, ".rysh/secrets/default/X"), "FAKE")
	write(t, filepath.Join(repo, ".rysh/rysh.config.yaml"), "ui: {}\n")
	write(t, filepath.Join(repo, "new.txt"), "untracked\n")
	if err := os.Symlink("docs/readme.md", filepath.Join(repo, "link.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hosts", filepath.Join(repo, "escape")); err != nil {
		t.Fatal(err)
	}
	run(t, repo, "add", "main.go", "docs/readme.md", ".gitignore", ".env", "deploy/key.pem", "link.md", "escape")
	run(t, repo, "commit", "-q", "-m", "init")
	projects = t.TempDir()
	write(t, filepath.Join(projects, "-some-project", sid+".jsonl"), `{"type":"user"}`+"\n")
	return repo, projects
}

func TestBuildPlanListsWhatGoesAndRefusesSecrets(t *testing.T) {
	repo, projects := fixture(t)
	p, err := Build(repo, "claude", sid, projects)
	if err != nil {
		t.Fatal(err)
	}
	got := append([]string(nil), p.Files...)
	sort.Strings(got)
	want := []string{".gitignore", "docs/readme.md", "link.md", "main.go", "new.txt"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("files %v, want %v", got, want)
	}
	refused := strings.Join(p.Refused, "\n")
	for _, r := range []string{".env", "deploy/key.pem", "escape", ".rysh/"} {
		if !strings.Contains(refused, r) {
			t.Errorf("refused list misses %q:\n%s", r, refused)
		}
	}
	if p.Transcript == "" || p.TranscriptBytes == 0 {
		t.Fatalf("transcript not found: %+v", p)
	}
	pv := strings.Join(p.Preview(), "\n")
	for _, w := range []string{"5 files", "transcript", ".env", "not sent"} {
		if !strings.Contains(pv, w) {
			t.Errorf("preview misses %q:\n%s", w, pv)
		}
	}
	if strings.Contains(pv, "FAKE") {
		t.Fatal("the preview showed a file's content")
	}
}

func TestBuildPlanRefusals(t *testing.T) {
	repo, projects := fixture(t)
	if _, err := Build(repo, "claude", "x; rm -rf ~", projects); err == nil {
		t.Error("an invalid session id must be refused")
	}
	if _, err := Build(repo, "claude", "11111111-2222-4333-8444-555555555555", projects); err == nil {
		t.Error("a missing transcript must be refused")
	}
	if _, err := Build(repo, "bash", sid, projects); err == nil {
		t.Error("only claude/codex panes move")
	}
	if _, err := Build(t.TempDir(), "claude", sid, projects); err == nil {
		t.Error("a cwd that is not a git repository must be refused")
	}
}

// The parts are gzip'd tars of exactly the planned files (symlinks as
// in-tree links) plus the transcript at TranscriptInSeed.
func TestWritePartsCarriesExactlyThePlan(t *testing.T) {
	repo, projects := fixture(t)
	p, err := Build(repo, "claude", sid, projects)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	var parts int
	err = p.WriteParts(1<<20, func(part int, r io.Reader) error {
		parts++
		zr, err := gzip.NewReader(r)
		if err != nil {
			return err
		}
		tr := tar.NewReader(zr)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			if h.Typeflag == tar.TypeSymlink && (filepath.IsAbs(h.Linkname) || strings.HasPrefix(h.Linkname, "..")) {
				t.Errorf("symlink out of the tree: %s -> %s", h.Name, h.Linkname)
			}
			b, _ := io.ReadAll(tr)
			if bytes.Contains(b, []byte("FAKE")) {
				t.Errorf("a refused file's content was packed in %s", h.Name)
			}
			names = append(names, h.Name)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(names)
	want := []string{".gitignore", TranscriptInSeed(sid), "docs/readme.md", "link.md", "main.go", "new.txt"}
	sort.Strings(want)
	if strings.Join(names, ",") != strings.Join(want, ",") || parts != 1 {
		t.Fatalf("parts=%d entries %v, want %v", parts, names, want)
	}
}

// A part budget smaller than the tree splits it, never mid-file.
func TestWritePartsSplits(t *testing.T) {
	repo, projects := fixture(t)
	p, err := Build(repo, "claude", sid, projects)
	if err != nil {
		t.Fatal(err)
	}
	parts := 0
	if err := p.WriteParts(16, func(int, io.Reader) error { parts++; return nil }); err != nil {
		t.Fatal(err)
	}
	if parts < 2 {
		t.Fatalf("a 16-byte budget gave %d part(s)", parts)
	}
}

// A repository's .git/config cannot make the listing run a command.
func TestBuildIgnoresARepoFsmonitor(t *testing.T) {
	repo, projects := fixture(t)
	marker := filepath.Join(t.TempDir(), "ran")
	run(t, repo, "config", "core.fsmonitor", "touch "+marker+"; echo")
	if _, err := Build(repo, "claude", sid, projects); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the repository's core.fsmonitor ran during the listing")
	}
}

// channels' second-reader review (BP security): every one of these must stay
// on the machine, in any case.
func TestSecretFilterReviewCases(t *testing.T) {
	for _, rel := range []string{
		".ENV", "prod.env", ".env.local", ".envrc", "KEY.PEM", "cert.Key", "store.pfx", "x.p12",
		"credentials.json", ".git-credentials", "infra/terraform.tfstate", "infra/terraform.tfstate.backup",
		".aws/credentials", "home/.aws/config", ".ssh/config", ".ssh/id_ed25519", ".docker/config.json",
		".kube/config", ".gnupg/pubring.kbx", "sub/.rysh/secrets/x", "deep/a/.rysh/variables/y",
		".netrc", ".npmrc", ".pypirc", "id_rsa.pub", "vault.kdbx", ".htpasswd",
	} {
		if !refused(rel) {
			t.Errorf("%s would be uploaded", rel)
		}
	}
	for _, rel := range []string{"main.go", "docs/env.md", "environment.go", "keys.go", "src/credentials_test_helper.go"} {
		if refused(rel) {
			t.Errorf("%s refused without cause", rel)
		}
	}
}

// The preview names every path that leaves (up to a cap, then a count), and
// the whole-transcript warning; its digest ties --yes to exactly this plan.
func TestPreviewListsPathsAndDigestTiesConsent(t *testing.T) {
	repo, projects := fixture(t)
	p, err := Build(repo, "claude", sid, projects)
	if err != nil {
		t.Fatal(err)
	}
	pv := strings.Join(p.Preview(), "\n")
	for _, f := range p.Files {
		if !strings.Contains(pv, f) {
			t.Errorf("preview misses %s", f)
		}
	}
	if !strings.Contains(pv, "WHOLE") || !strings.Contains(pv, p.Digest()) {
		t.Errorf("preview must warn about the whole transcript and show the digest:\n%s", pv)
	}
	p2, _ := Build(repo, "claude", sid, projects)
	if p.Digest() != p2.Digest() || len(p.Digest()) != 12 {
		t.Fatalf("digest not stable: %q %q", p.Digest(), p2.Digest())
	}
	write(t, filepath.Join(repo, "main.go"), "package main\n// changed after the preview\n")
	p3, _ := Build(repo, "claude", sid, projects)
	if p3.Digest() == p.Digest() {
		t.Fatal("a file changed after the preview must change the digest")
	}
}

// A planned file swapped for a symlink before packing is not followed.
func TestWritePartsRefusesASwappedSymlink(t *testing.T) {
	repo, projects := fixture(t)
	p, err := Build(repo, "claude", sid, projects)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(repo, "main.go")
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hosts", target); err != nil {
		t.Fatal(err)
	}
	err = p.WriteParts(1<<20, func(int, io.Reader) error { return nil })
	if err == nil {
		t.Fatal("a file swapped for a symlink after planning must be refused")
	}
}

// channels' re-read: secrets.yaml/.yml, *.secret(s), PuTTY keys, and names
// that contain "credential" (not source code).
func TestSecretFilterReReadCases(t *testing.T) {
	for _, rel := range []string{"secrets.yaml", "config/secrets.yml", "app.secret", "prod.secrets", "Secrets.json",
		"keys/server.ppk", "gcp-credentials.json", "aws_credentials", "credentials.yaml", "deploy/Service-Credentials.txt"} {
		if !refused(rel) {
			t.Errorf("%s would be uploaded", rel)
		}
	}
	for _, rel := range []string{"src/credentials_test_helper.go", "lib/credential_store.ts", "docs/credentials.md", "secretary.go"} {
		if refused(rel) {
			t.Errorf("%s refused without cause (source or docs)", rel)
		}
	}
}

// boat-api's seed totals (3b29520d): at most 2 GiB and 100000 entries in all
// parts together. The plan refuses a tree over either BEFORE anything is
// uploaded, instead of a 413 in the middle of the move.
func TestBuildRefusesATreeOverTheSeedTotals(t *testing.T) {
	repo, projects := fixture(t)
	p, err := Build(repo, "claude", sid, projects)
	if err != nil {
		t.Fatal(err)
	}
	oldB, oldN := maxSeedBytes, maxSeedEntries
	t.Cleanup(func() { maxSeedBytes, maxSeedEntries = oldB, oldN })

	maxSeedBytes, maxSeedEntries = p.Bytes+p.TranscriptBytes-1, 1<<20
	if _, err := Build(repo, "claude", sid, projects); err == nil || !strings.Contains(err.Error(), "GiB") && !strings.Contains(err.Error(), "MiB") && !strings.Contains(err.Error(), "bytes") {
		t.Fatalf("a tree over the byte total must be refused, got %v", err)
	}
	maxSeedBytes, maxSeedEntries = 1<<40, len(p.Files) // + the transcript = one over
	if _, err := Build(repo, "claude", sid, projects); err == nil || !strings.Contains(err.Error(), "files") {
		t.Fatalf("a tree over the entry total must be refused, got %v", err)
	}
	maxSeedBytes, maxSeedEntries = p.Bytes+p.TranscriptBytes, len(p.Files)+1
	if _, err := Build(repo, "claude", sid, projects); err != nil {
		t.Fatalf("a tree exactly at the totals must pass: %v", err)
	}
}
