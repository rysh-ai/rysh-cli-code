// SPDX-License-Identifier: Apache-2.0

package skills

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// Row SK (rr-order-206; security-lead ledger 388 SKL-3..8): the client makes
// the bundled rysh skills available in the user's Claude Code and Codex skills
// dirs, and never clobbers a copy that is not its own. Every test builds a
// throwaway HOME; nothing here opens a socket (the package has no network
// code, and the suite also runs under sandbox-exec deny network*).

const (
	oldCommit = "1111111111111111111111111111111111111111"
	newCommit = "2222222222222222222222222222222222222222"
)

// makeTar builds a git-archive-shaped tar: a pax global header with the
// commit, then skills/<name>/... entries with git's 0664/0775 modes.
func makeTar(t *testing.T, commit string, files map[string]string, exec ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header",
		PAXRecords: map[string]string{"comment": commit}}); err != nil {
		t.Fatal(err)
	}
	isExec := map[string]bool{}
	for _, e := range exec {
		isExec[e] = true
	}
	var names []string
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	dirs := map[string]bool{}
	for _, n := range names {
		for d := path.Dir(n); d != "." && !dirs[d]; d = path.Dir(d) { // tar names are slash paths on every OS
			dirs[d] = true
		}
	}
	var dl []string
	for d := range dirs {
		dl = append(dl, d)
	}
	sort.Strings(dl)
	for _, d := range dl {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: d + "/", Mode: 0o775}); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range names {
		mode := int64(0o664)
		if isExec[n] {
			mode = 0o775
		}
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: n, Mode: mode, Size: int64(len(files[n]))}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(files[n]))
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func bundle(t *testing.T, commit, body string) *Bundle {
	t.Helper()
	b, err := Parse(commit, makeTar(t, commit, map[string]string{
		"skills/alpha/SKILL.md":         "alpha " + body,
		"skills/alpha/scripts/run.py":   "print('alpha')",
		"skills/beta/SKILL.md":          "beta " + body,
		"skills/beta/references/ref.md": "ref",
	}, "skills/alpha/scripts/run.py"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// home makes a HOME with the Claude Code and Codex roots present (an agent
// that is installed has its root dir).
func home(t *testing.T) (string, []Target) {
	t.Helper()
	needWrites(t)
	return homeDirs(t)
}

// needWrites skips a test that installs where skills install refuses to write.
func needWrites(t *testing.T) {
	t.Helper()
	if !writesSupported {
		t.Skipf("SKIP on %s (NOT a pass): skills install refuses to write here (%s); TestWritesRefusedWhereUnsupportedWriteNothing checks that refusal", runtime.GOOS, StateUnsupported)
	}
}

// homeDirs is home without the check: for the test of the refusal itself.
func homeDirs(t *testing.T) (string, []Target) {
	t.Helper()
	h := t.TempDir()
	for _, d := range []string{".claude", ".codex"} {
		if err := os.Mkdir(filepath.Join(h, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ts, err := DefaultTargets(h, "")
	if err != nil {
		t.Fatal(err)
	}
	return h, ts
}

func states(rs []Result) map[string]string {
	m := map[string]string{}
	for _, r := range rs {
		m[r.Target+"/"+r.Skill] = r.State
	}
	return m
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestParseRefusesWhatIsNotAPlainSkillsTree(t *testing.T) {
	if _, err := Parse(oldCommit, makeTar(t, newCommit, map[string]string{"skills/a/SKILL.md": "x"})); err == nil {
		t.Error("a tar whose commit is not the pin must be refused")
	}
	for name, files := range map[string]map[string]string{
		"outside skills/": {"other/a/SKILL.md": "x"},
		"dot-dot":         {"skills/a/../../etc/x": "x"},
		"absolute":        {"/skills/a/SKILL.md": "x"},
		"file at top":     {"skills/SKILL.md": "x"},
	} {
		if _, err := Parse(oldCommit, makeTar(t, oldCommit, files)); err == nil {
			t.Errorf("%s: must be refused", name)
		}
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": oldCommit}})
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: "skills/a/SKILL.md", Linkname: "/etc/passwd"})
	_ = tw.Close()
	if _, err := Parse(oldCommit, buf.Bytes()); err == nil {
		t.Error("a symlink entry must be refused")
	}
}

// The embedded bundle is the five rysh skills at the pin, without tests.
func TestEmbeddedBundleIsTheFiveSkillsAtThePin(t *testing.T) {
	b, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range b.Skills {
		names = append(names, s.Name)
		hasSkill := false
		for _, f := range s.Files {
			if f.Path == "SKILL.md" {
				hasSkill = true
			}
			if base := filepath.Base(f.Path); strings.HasPrefix(base, "test_") || strings.HasPrefix(base, "harness_") || strings.HasSuffix(base, "_testing.py") {
				t.Errorf("%s/%s: test and harness files stay out of the bundle (SK-2)", s.Name, f.Path)
			}
		}
		if !hasSkill {
			t.Errorf("%s has no SKILL.md", s.Name)
		}
	}
	if got := strings.Join(names, ","); got != "rysh,rysh-fanout,rysh-fleet,rysh-fleet-agent,rysh-peer" {
		t.Fatalf("skills %s", got)
	}
	if len(b.Commit) != 40 {
		t.Fatalf("commit %q", b.Commit)
	}
}

// A fresh HOME gets every bundled skill in both dirs, each with a marker that
// names the commit and every file's hash (SKL-5); modes are 0644/0755 with
// exec bits only where the pin has them, never world-writable (SKL-4).
func TestFreshHomeGetsEverySkillMarked(t *testing.T) {
	b, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	h, ts := home(t)
	rs := Install(b, ts, Options{RyshVersion: "v0.2.20"})
	for _, tg := range []string{"claude", "codex"} {
		for _, s := range b.Skills {
			if st := states(rs)[tg+"/"+s.Name]; st != StateInstalled {
				t.Errorf("%s/%s: %s", tg, s.Name, st)
			}
		}
	}
	dir := filepath.Join(h, ".claude", "skills", "rysh")
	var m Marker
	if err := json.Unmarshal([]byte(read(t, filepath.Join(dir, MarkerName))), &m); err != nil {
		t.Fatal(err)
	}
	if m.ManagedBy != "rysh" || m.Commit != b.Commit || m.RyshVersion != "v0.2.20" || m.Files["SKILL.md"] == "" {
		t.Fatalf("marker %+v", m)
	}
	_ = filepath.WalkDir(filepath.Join(h, ".codex", "skills"), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		info, _ := os.Lstat(p)
		mode := info.Mode().Perm()
		if mode&0o002 != 0 {
			t.Errorf("%s is world-writable (%o)", p, mode)
		}
		if info.Mode().IsRegular() && mode != 0o644 && mode != 0o755 {
			t.Errorf("%s mode %o, want 0644 or 0755", p, mode)
		}
		return nil
	})
}

func TestExecBitsOnlyWhereThePinHasThem(t *testing.T) {
	_, ts := home(t)
	Install(bundle(t, oldCommit, "v1"), ts, Options{})
	for p, want := range map[string]os.FileMode{"alpha/scripts/run.py": 0o755, "alpha/SKILL.md": 0o644, "beta/references/ref.md": 0o644} {
		info, err := os.Stat(filepath.Join(ts[0].Dir, p))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s mode %o, want %o", p, info.Mode().Perm(), want)
		}
	}
}

// A user's own copy (no marker) is never touched, and is reported.
func TestUnmarkedUserCopyIsUntouched(t *testing.T) {
	_, ts := home(t)
	mine := filepath.Join(ts[0].Dir, "alpha")
	if err := os.MkdirAll(mine, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mine, "SKILL.md"), []byte("my own"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, f := range []func() []Result{
		func() []Result { return Install(bundle(t, oldCommit, "v1"), ts, Options{}) },
		func() []Result { return Install(bundle(t, oldCommit, "v1"), ts, Options{Force: true}) },
		func() []Result { return Remove(ts, nil, true) },
	} {
		rs := f()
		if st := states(rs)["claude/alpha"]; st != StateUserCopy {
			t.Errorf("state %q, want %q", st, StateUserCopy)
		}
		if got := read(t, filepath.Join(mine, "SKILL.md")); got != "my own" {
			t.Fatalf("the user's copy changed: %q", got)
		}
		if _, err := os.Stat(filepath.Join(mine, MarkerName)); err == nil {
			t.Fatal("a marker was written into the user's copy")
		}
	}
}

// An upgrade replaces only an unmodified marked dir; a user-edited one is
// reported and kept, and only --force replaces it (SKL-5).
func TestUpgradeReplacesOnlyUnmodifiedMarkedDirs(t *testing.T) {
	_, ts := home(t)
	Install(bundle(t, oldCommit, "v1"), ts, Options{})
	edited := filepath.Join(ts[0].Dir, "beta", "SKILL.md")
	if err := os.WriteFile(edited, []byte("beta edited by me"), 0o644); err != nil {
		t.Fatal(err)
	}
	nb := bundle(t, newCommit, "v2")
	rs := Install(nb, ts, Options{})
	want := map[string]string{
		"claude/alpha": StateUpdated, "claude/beta": StateModified,
		"codex/alpha": StateUpdated, "codex/beta": StateUpdated,
	}
	for k, w := range want {
		if st := states(rs)[k]; st != w {
			t.Errorf("%s: %s, want %s", k, st, w)
		}
	}
	if got := read(t, filepath.Join(ts[0].Dir, "alpha", "SKILL.md")); got != "alpha v2" {
		t.Errorf("alpha not updated: %q", got)
	}
	if got := read(t, edited); got != "beta edited by me" {
		t.Fatalf("an edited marked dir was replaced without --force: %q", got)
	}
	if st := states(Install(nb, ts, Options{}))["claude/alpha"]; st != StateCurrent {
		t.Errorf("a second run changes nothing: %s", st)
	}
	if st := states(Install(nb, ts, Options{Force: true}))["claude/beta"]; st != StateUpdated {
		t.Errorf("--force replaces the edited marked dir: %s", st)
	}
	if got := read(t, edited); got != "beta v2" {
		t.Fatalf("after --force: %q", got)
	}
}

// An added file in a marked dir also counts as an edit.
func TestAnAddedFileIsAnEdit(t *testing.T) {
	_, ts := home(t)
	Install(bundle(t, oldCommit, "v1"), ts, Options{})
	if err := os.WriteFile(filepath.Join(ts[0].Dir, "alpha", "notes.txt"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if st := states(Install(bundle(t, newCommit, "v2"), ts, Options{}))["claude/alpha"]; st != StateModified {
		t.Fatalf("state %s", st)
	}
}

// Symlinks are refused at every level (SKL-3): the skills dir, a skill dir,
// and a file inside a marked dir; nothing is written through a link.
func TestSymlinksAreRefused(t *testing.T) {
	h, ts := home(t)
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(h, ".claude", "skills")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(h, ".codex", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(h, ".codex", "skills", "alpha")); err != nil {
		t.Fatal(err)
	}
	rs := Install(bundle(t, oldCommit, "v1"), ts, Options{Force: true})
	for _, k := range []string{"claude/alpha", "claude/beta", "codex/alpha"} {
		if st := states(rs)[k]; st != StateRefusedSymlink {
			t.Errorf("%s: %s, want %s", k, st, StateRefusedSymlink)
		}
	}
	if st := states(rs)["codex/beta"]; st != StateInstalled {
		t.Errorf("codex/beta: %s", st)
	}
	if ents, _ := os.ReadDir(elsewhere); len(ents) != 0 {
		t.Fatalf("something was written through a symlink: %v", ents)
	}

	// A file in a marked dir replaced by a link: the dir counts as edited.
	_, ts2 := home(t)
	Install(bundle(t, oldCommit, "v1"), ts2, Options{})
	f := filepath.Join(ts2[0].Dir, "beta", "SKILL.md")
	_ = os.Remove(f)
	if err := os.Symlink("/etc/hosts", f); err != nil {
		t.Fatal(err)
	}
	if st := states(Install(bundle(t, newCommit, "v2"), ts2, Options{}))["claude/beta"]; st != StateModified {
		t.Fatalf("state %s", st)
	}
}

// A root that does not exist (the agent is not installed) is not created by
// the automatic path; an explicit install creates it.
func TestMissingRootOnlyWithCreate(t *testing.T) {
	needWrites(t)
	h := t.TempDir()
	ts, err := DefaultTargets(h, "")
	if err != nil {
		t.Fatal(err)
	}
	if st := states(Install(bundle(t, oldCommit, "v1"), ts, Options{}))["codex/alpha"]; st != StateNoTarget {
		t.Fatalf("state %s", st)
	}
	if _, err := os.Lstat(filepath.Join(h, ".codex")); err == nil {
		t.Fatal("~/.codex was created without an explicit install")
	}
	if st := states(Install(bundle(t, oldCommit, "v1"), ts, Options{CreateRoots: true}))["codex/alpha"]; st != StateInstalled {
		t.Fatalf("explicit install: %s", st)
	}
}

// CODEX_HOME moves the Codex root.
func TestCodexHome(t *testing.T) {
	needWrites(t)
	h := t.TempDir()
	ch := filepath.Join(t.TempDir(), "codexhome")
	if err := os.Mkdir(ch, 0o755); err != nil {
		t.Fatal(err)
	}
	ts, err := DefaultTargets(h, ch)
	if err != nil {
		t.Fatal(err)
	}
	Install(bundle(t, oldCommit, "v1"), ts, Options{})
	if _, err := os.Stat(filepath.Join(ch, "skills", "alpha", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
}

// Remove deletes only marked, unedited dirs; never anything else (SKL-6).
func TestRemoveOnlyMarked(t *testing.T) {
	_, ts := home(t)
	Install(bundle(t, oldCommit, "v1"), ts, Options{})
	if err := os.WriteFile(filepath.Join(ts[0].Dir, "beta", "SKILL.md"), []byte("edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(ts[0].Dir, "someone-else")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	rs := Remove(ts, nil, false)
	if s := states(rs); s["claude/alpha"] != StateRemoved || s["claude/beta"] != StateModified || s["codex/beta"] != StateRemoved {
		t.Fatalf("%v", s)
	}
	if _, err := os.Stat(filepath.Join(ts[0].Dir, "alpha")); err == nil {
		t.Fatal("alpha still there")
	}
	if _, err := os.Stat(filepath.Join(ts[0].Dir, "beta", "SKILL.md")); err != nil {
		t.Fatal("an edited marked dir was removed without --force")
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal("a dir rysh did not install was removed")
	}
	if s := states(Remove(ts, []string{"beta"}, true)); s["claude/beta"] != StateRemoved {
		t.Fatalf("--force: %v", s)
	}
}

// Status shows states only, never file contents (SKL-6).
func TestStatusShowsNoContents(t *testing.T) {
	_, ts := home(t)
	b := bundle(t, oldCommit, "SECRETISH-CONTENT")
	Install(b, ts, Options{})
	rs := Status(bundle(t, newCommit, "v2"), ts)
	for _, r := range rs {
		if strings.Contains(r.State+r.Path+r.Detail, "SECRETISH") {
			t.Fatalf("status carries file contents: %+v", r)
		}
	}
	if s := states(rs); s["claude/alpha"] != StateOutdated {
		t.Fatalf("%v", s)
	}
	if s := states(Status(b, ts)); s["claude/alpha"] != StateCurrent {
		t.Fatalf("%v", s)
	}
}

// The copy RYSH_SKILLS_DIR names is absolute, user-owned and read-only (SKL-7).
func TestReadOnlyCopy(t *testing.T) {
	needWrites(t)
	dir := filepath.Join(realTemp(t), "skills")
	t.Cleanup(func() { _ = makeWritable(dir) })
	b := bundle(t, oldCommit, "v1")
	got, err := ReadOnlyCopy(b, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(got) || got != filepath.Join(dir, oldCommit) {
		t.Fatalf("dir %q", got)
	}
	_ = filepath.WalkDir(got, func(p string, d fs.DirEntry, err error) error {
		info, _ := os.Lstat(p)
		if info.Mode().Perm()&0o222 != 0 {
			t.Errorf("%s is writable (%o)", p, info.Mode().Perm())
		}
		return nil
	})
	if got := read(t, filepath.Join(got, "alpha", "SKILL.md")); got != "alpha v1" {
		t.Fatalf("%q", got)
	}
	again, err := ReadOnlyCopy(b, dir) // idempotent
	if err != nil || again != got {
		t.Fatalf("%q %v", again, err)
	}
}

// Auto (first run and after an upgrade): opt-out is checked before any write;
// otherwise it installs once per bundle commit and returns the read-only copy.
func TestAutoOptOutWritesNothing(t *testing.T) {
	h, _ := home(t)
	t.Cleanup(func() { _ = makeWritable(h) })
	before := tree(t, h)
	dir, rs, err := Auto(bundle(t, oldCommit, "v1"), AutoConfig{Home: h, RyshDir: filepath.Join(h, ".rysh"), OptedOut: true})
	if err != nil || dir != "" || len(rs) != 0 {
		t.Fatalf("%q %v %v", dir, rs, err)
	}
	if after := tree(t, h); after != before {
		t.Fatalf("opt-out wrote:\n%s\nvs\n%s", after, before)
	}
}

func TestAutoInstallsOncePerCommit(t *testing.T) {
	h, _ := home(t)
	h, _ = filepath.EvalSymlinks(h)
	t.Cleanup(func() { _ = makeWritable(filepath.Join(h, ".rysh")) })
	c := AutoConfig{Home: h, RyshDir: filepath.Join(h, ".rysh"), RyshVersion: "v0.2.20"}
	dir, rs, err := Auto(bundle(t, oldCommit, "v1"), c)
	if err != nil || dir != filepath.Join(h, ".rysh", "skills", oldCommit) {
		t.Fatalf("%q %v", dir, err)
	}
	if states(rs)["claude/alpha"] != StateInstalled {
		t.Fatalf("%v", states(rs))
	}
	// Same commit again: nothing to do, the user's removal of a skill sticks.
	if err := os.RemoveAll(filepath.Join(h, ".claude", "skills", "alpha")); err != nil {
		t.Fatal(err)
	}
	if _, rs, _ := Auto(bundle(t, oldCommit, "v1"), c); len(rs) != 0 {
		t.Fatalf("same commit re-ran: %v", states(rs))
	}
	// An upgrade installs again.
	dir2, rs, err := Auto(bundle(t, newCommit, "v2"), c)
	if err != nil || dir2 != filepath.Join(h, ".rysh", "skills", newCommit) || states(rs)["claude/alpha"] != StateInstalled || states(rs)["claude/beta"] != StateUpdated {
		t.Fatalf("%q %v %v", dir2, states(rs), err)
	}
}

// realTemp is t.TempDir() with links resolved (macOS /var is /private/var).
func realTemp(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// tree lists every path under root with its mode and size.
func tree(t *testing.T, root string) string {
	t.Helper()
	var sb strings.Builder
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		info, _ := os.Lstat(p)
		rel, _ := filepath.Rel(root, p)
		sb.WriteString(rel + " " + info.Mode().String() + "\n")
		return nil
	})
	return sb.String()
}
