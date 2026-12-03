// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package privfile

import (
	"os"
	"path/filepath"
	"testing"
)

// P8-7: the Unix behaviour is the 0600/0700 rule the call sites had.
func TestUnixModes(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "f")
	if err := WriteFile(f, []byte("x")); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(f); fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v, want 0600", fi.Mode().Perm())
	}
	d := filepath.Join(dir, "d")
	if err := MkdirAll(d); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(d); fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v, want 0700", fi.Mode().Perm())
	}
}

func TestUnixCheckRefusesGroupOrOtherBits(t *testing.T) {
	dir := t.TempDir()
	for _, m := range []os.FileMode{0o644, 0o640, 0o604, 0o660} {
		f := filepath.Join(dir, m.String())
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(f, m); err != nil {
			t.Fatal(err)
		}
		if err := Check(f); err == nil {
			t.Errorf("Check passed a %v file", m)
		}
	}
	d := filepath.Join(dir, "open")
	if err := os.Mkdir(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Check(d); err == nil {
		t.Error("Check passed a 0755 dir")
	}
	if err := MkdirAll(d); err == nil {
		t.Error("MkdirAll accepted an existing 0755 dir")
	}
}

func TestUnixCheckRefusesASymlink(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "f")
	if err := WriteFile(f, []byte("x")); err != nil {
		t.Fatal(err)
	}
	l := filepath.Join(dir, "l")
	if err := os.Symlink(f, l); err != nil {
		t.Fatal(err)
	}
	if err := Check(l); err == nil {
		t.Fatal("Check passed a symlink")
	}
}

func TestUnixMkdirAllOwnerOnlyLeavesExistingDirs(t *testing.T) {
	base := t.TempDir()
	open := filepath.Join(base, "open")
	if err := os.Mkdir(open, 0o755); err != nil {
		t.Fatal(err)
	}
	os.Chmod(open, 0o755)
	d := filepath.Join(open, "a", "b")
	if err := MkdirAllOwnerOnly(d); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{d, filepath.Dir(d)} {
		if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o700 {
			t.Errorf("%s mode %v, want 0700", p, fi.Mode().Perm())
		}
	}
	if fi, _ := os.Stat(open); fi.Mode().Perm() != 0o755 {
		t.Errorf("existing dir changed to %v (os.MkdirAll leaves it)", fi.Mode().Perm())
	}
}

func TestUnixTightenDir(t *testing.T) {
	d := filepath.Join(t.TempDir(), "d")
	os.Mkdir(d, 0o755)
	os.Chmod(d, 0o755)
	if err := TightenDir(d); err != nil {
		t.Fatal(err)
	}
	if err := Check(d); err != nil {
		t.Fatalf("after TightenDir: %v", err)
	}
}
