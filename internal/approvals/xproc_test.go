// SPDX-License-Identifier: Apache-2.0

package approvals

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	xprocChildEnv = "RYSH_APPROVALS_XPROC_CHILD"
	xprocRootEnv  = "RYSH_APPROVALS_XPROC_ROOT"
	xprocProcs    = 6
	xprocEach     = 25
)

// Several processes record into one approvals file at once — the daemon and a
// CLI, or parallel test binaries sharing the test default file — and no
// record may be lost: mu serialises only within one process, so the
// read-modify-write needs a lock the other processes see too.
func TestRecordFromConcurrentProcessesKeepsEveryRecord(t *testing.T) {
	if n := os.Getenv(xprocChildEnv); n != "" {
		root := os.Getenv(xprocRootEnv)
		for i := 0; i < xprocEach; i++ {
			store := filepath.Join(root, "p"+n+"-"+strconv.Itoa(i), ".rysh", "mcp.json")
			if err := Record("mcp", store, "a", "h"); err != nil {
				fmt.Fprintln(os.Stderr, "record:", err)
				os.Exit(2)
			}
		}
		return
	}
	file := filepath.Join(t.TempDir(), "approvals.json")
	root := t.TempDir()
	var cmds []*exec.Cmd
	for p := 0; p < xprocProcs; p++ {
		cmd := exec.Command(os.Args[0], "-test.run=^TestRecordFromConcurrentProcessesKeepsEveryRecord$", "-test.count=1")
		cmd.Env = append(os.Environ(), xprocChildEnv+"="+strconv.Itoa(p), xprocRootEnv+"="+root, "RYSH_APPROVALS_FILE="+file)
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, cmd)
	}
	for _, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("child: %v", err)
		}
	}
	t.Setenv("RYSH_APPROVALS_FILE", file)
	recs, err := load()
	if err != nil {
		t.Fatal(err)
	}
	if want := xprocProcs * xprocEach; len(recs) != want {
		t.Fatalf("%d of %d records survived concurrent writers", len(recs), want)
	}
}

// Test binaries never share one default approvals file: every worker on a
// machine runs as the same user, and a shared file let one package's (or
// another checkout's) test binary drop or bloat another's records. Each test
// process gets its own file and hands it to its children through
// RYSH_APPROVALS_FILE, so a daemon a test starts still reads the test's file.
func TestTestBinariesGetTheirOwnDefaultFile(t *testing.T) {
	const childEnv = "RYSH_APPROVALS_OWNFILE_CHILD"
	if os.Getenv(childEnv) != "" {
		fmt.Print("FILE=" + File())
		return
	}
	child := func(env []string) string {
		cmd := exec.Command(os.Args[0], "-test.run=^TestTestBinariesGetTheirOwnDefaultFile$", "-test.count=1")
		cmd.Env = append(env, childEnv+"=1")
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
		if j := strings.IndexAny(f, "\n"); j >= 0 {
			f = f[:j]
		}
		return strings.TrimSuffix(f, "PASS")
	}
	var clean []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "RYSH_APPROVALS_FILE=") {
			clean = append(clean, kv)
		}
	}
	a, b := child(clean), child(clean)
	if a == "" || a == b {
		t.Fatalf("two test processes share the default approvals file %q", a)
	}
	// A child of a test process inherits its file.
	if got := child(append(clean, "RYSH_APPROVALS_FILE="+a)); got != a {
		t.Fatalf("a child read %q, not its parent's %q", got, a)
	}
}
