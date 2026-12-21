// SPDX-License-Identifier: Apache-2.0

package channels

// A store write that fails (web, FE-25 L3 lint: ineffassign in writeJSON)
// returns the error and leaves the old file in place, with no temp file left.

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestFailedStoreWriteKeepsTheOldFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "drafts.json")
	if err := writeJSON(path, map[string]string{"keep": "me"}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	orig := writeTemp
	writeTemp = func(f *os.File, b []byte) (int, error) {
		n, _ := f.Write(b[:len(b)/2])
		return n, errors.New("disk full")
	}
	defer func() { writeTemp = orig }()

	if err := writeJSON(path, map[string]string{"new": "value that must not land"}); err == nil {
		t.Error("a failed write returned no error")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("a failed write replaced the store: %q, want %q", after, before)
	}
	left, _ := filepath.Glob(filepath.Join(dir, ".drafts.json.*"))
	if len(left) != 0 {
		t.Errorf("temp files left behind: %v", left)
	}
}
