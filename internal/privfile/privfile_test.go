// SPDX-License-Identifier: Apache-2.0

package privfile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteFileRoundTripsAndPassesCheck(t *testing.T) {
	p := filepath.Join(t.TempDir(), "token")
	if err := WriteFile(p, []byte("secret-1")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "secret-1" {
		t.Fatalf("read back %q, %v", b, err)
	}
	if err := Check(p); err != nil {
		t.Fatalf("Check after WriteFile: %v", err)
	}
}

func TestWriteFileReplacesAndLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "token")
	for _, v := range []string{"one", "two"} {
		if err := WriteFile(p, []byte(v)); err != nil {
			t.Fatalf("WriteFile %s: %v", v, err)
		}
	}
	if b, _ := os.ReadFile(p); string(b) != "two" {
		t.Fatalf("got %q, want two", b)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("dir holds %d entries, want only the file (no temp left)", len(ents))
	}
}

func TestMkdirAllMakesPrivateDirs(t *testing.T) {
	d := filepath.Join(t.TempDir(), "a", "b")
	if err := MkdirAll(d); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	for _, p := range []string{d, filepath.Dir(d)} {
		if err := Check(p); err != nil {
			t.Fatalf("Check %s: %v", p, err)
		}
	}
	if err := MkdirAll(d); err != nil {
		t.Fatalf("MkdirAll on an existing private dir: %v", err)
	}
	if err := WriteFile(filepath.Join(d, "k"), []byte("x")); err != nil {
		t.Fatalf("WriteFile in it: %v", err)
	}
}

func TestCheckRefusesAMissingPath(t *testing.T) {
	if err := Check(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("Check of a missing path passed")
	}
}
