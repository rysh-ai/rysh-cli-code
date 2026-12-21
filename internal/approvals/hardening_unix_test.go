// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package approvals

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The lock file sits beside the approvals file, in a directory someone else
// may have written to (a test temp dir, a shared home): a symlink planted as
// approvals.json.lock must not be followed, so the lock never opens or
// creates a file of the planter's choosing.
func TestRecordRefusesASymlinkedLockFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "approvals.json")
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Symlink(target, file+".lock"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RYSH_APPROVALS_FILE", file)
	store := filepath.Join(t.TempDir(), "proj", ".rysh", "mcp.json")
	if err := Record("mcp", store, "a", "h"); err == nil {
		t.Fatal("Record took a lock through a symlinked lock file")
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("the symlink target was created (lstat: %v)", err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("an approval was written past a refused lock (stat: %v)", err)
	}
}

// A test process keeps its default approvals file in a directory it made
// itself: a directory planted ahead of it under the shared temp dir (here a
// symlink to somewhere else) is never used.
func TestTestDefaultFileIgnoresAPlantedDirectory(t *testing.T) {
	const childEnv = "RYSH_APPROVALS_PLANTED_CHILD"
	if os.Getenv(childEnv) != "" {
		fmt.Print("FILE=" + File() + "\n")
		return
	}
	tmp := t.TempDir()
	planted := t.TempDir()
	if err := os.Symlink(planted, filepath.Join(tmp, fmt.Sprintf("rysh-test-approvals-%d", os.Getuid()))); err != nil {
		t.Fatal(err)
	}
	got := childFile(t, os.Args[0], "^TestTestDefaultFileIgnoresAPlantedDirectory$", childEnv, "TMPDIR="+tmp)
	if got == "" {
		t.Fatal("the test process got no approvals file")
	}
	if strings.HasPrefix(got, planted+string(filepath.Separator)) || strings.Contains(got, fmt.Sprintf("rysh-test-approvals-%d%c", os.Getuid(), filepath.Separator)) {
		t.Fatalf("the default file %q is in the planted directory", got)
	}
	fi, err := os.Lstat(filepath.Dir(got))
	if err != nil {
		t.Fatal(err)
	}
	if !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("the default file's directory is %v, want a 0700 directory", fi.Mode())
	}
}

// Whether a process is a test binary is decided by how it was built, not by
// its name: a test binary renamed (go test -o, or approvals.test.exe on
// Windows) still never writes the user's own approvals.
func TestRenamedTestBinaryNeverUsesTheRealHome(t *testing.T) {
	const childEnv = "RYSH_APPROVALS_RENAMED_CHILD"
	if os.Getenv(childEnv) != "" {
		fmt.Print("FILE=" + File() + "\n")
		return
	}
	renamed := renamedTestBinary(t)
	home := t.TempDir()
	got := childFile(t, renamed, "^TestRenamedTestBinaryNeverUsesTheRealHome$", childEnv, "HOME="+home)
	if got == "" || strings.HasPrefix(got, home+string(filepath.Separator)) {
		t.Fatalf("a renamed test binary uses %q, inside its home %q", got, home)
	}
}

// childFile runs bin as a child test process for run (without any
// RYSH_APPROVALS_FILE, plus extra env) and returns the FILE= line it prints.
func childFile(t *testing.T, bin, run, childEnv string, extra ...string) string {
	t.Helper()
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "RYSH_APPROVALS_FILE=") {
			env = append(env, kv)
		}
	}
	cmd := exec.Command(bin, "-test.run="+run, "-test.count=1")
	cmd.Env = append(append(env, extra...), childEnv+"=1")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("child: %v", err)
	}
	s := string(out)
	i := strings.Index(s, "FILE=")
	if i < 0 {
		t.Fatalf("child printed no file: %q", s)
	}
	f := s[i+len("FILE="):]
	if j := strings.IndexByte(f, '\n'); j >= 0 {
		f = f[:j]
	}
	return f
}

func copyExecutable(t *testing.T, from, to string) {
	t.Helper()
	src, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		t.Fatal(err)
	}
	if err := dst.Close(); err != nil {
		t.Fatal(err)
	}
}

// renamedTestBinary puts this test binary under another name and returns
// its path: an APFS clone where it can (the same bytes and signature as the
// running image), else a copy, in a kept fixture dir that outlives the test
// (E-113).
func renamedTestBinary(t *testing.T) string {
	t.Helper()
	renamed := filepath.Join(keptFixtureDir(t), "renamed-binary")
	if err := cloneFile(os.Args[0], renamed); err != nil {
		copyExecutable(t, os.Args[0], renamed)
	}
	return renamed
}

// E-113: the renamed binary is a new file macOS scans when it is exec'd;
// removed with t.TempDir while syspolicyd still scans it, it crashes
// syspolicyd (as the actors stand-ins did, E-110 / GK-ACTORS). So it
// outlives its test.
func TestRenamedTestBinaryOutlivesItsTest(t *testing.T) {
	var p string
	t.Run("use", func(t *testing.T) { p = renamedTestBinary(t) })
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("the renamed test binary was removed with its test, while syspolicyd may still scan it: %v", err)
	}
}
