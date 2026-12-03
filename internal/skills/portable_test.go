// SPDX-License-Identifier: Apache-2.0

package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// release rehearsal 11-15 (B1): goreleaser builds windows_amd64, where
// syscall.O_NOFOLLOW does not exist. Only the build-tagged nofollow_*.go files
// may name it; every other file uses oNoFollow. (The cross-compile itself is
// GOOS=windows go vet ./internal/skills/, in the evidence.)
func TestOnlyBuildTaggedFilesNameONoFollow(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasPrefix(f, "nofollow_") || strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "syscall.O_NOFOLLOW") {
			t.Errorf("%s names syscall.O_NOFOLLOW, which windows lacks: use oNoFollow", f)
		}
	}
}

// On windows (no O_NOFOLLOW yet) every write path refuses, fail closed, and
// writes nothing: security-lead / rysh-sprinter 11-15. A no-follow form for
// windows is a 0.2.21 row with its own read.
func TestWritesRefusedWhereUnsupportedWriteNothing(t *testing.T) {
	old := writesSupported
	writesSupported = false
	t.Cleanup(func() { writesSupported = old })
	h, ts := homeDirs(t)
	before := tree(t, h)
	b := bundle(t, oldCommit, "v1")
	for _, r := range Install(b, ts, Options{CreateRoots: true}) {
		if r.State != StateUnsupported {
			t.Fatalf("install: %+v", r)
		}
	}
	if rs := Remove(ts, nil, true); len(rs) != 0 && rs[0].State != StateUnsupported {
		t.Fatalf("remove: %+v", rs)
	}
	if _, err := ReadOnlyCopy(b, filepath.Join(h, ".rysh", "skills")); err == nil {
		t.Fatal("read-only copy must refuse")
	}
	if dir, rs, err := Auto(b, AutoConfig{Home: h, RyshDir: filepath.Join(h, ".rysh")}); dir != "" || len(rs) != 0 || err == nil {
		t.Fatalf("auto: %q %v %v", dir, rs, err)
	}
	if after := tree(t, h); after != before {
		t.Fatalf("a refused platform wrote:\n%s\nvs\n%s", after, before)
	}
}
