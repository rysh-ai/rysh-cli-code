// SPDX-License-Identifier: Apache-2.0

package privfile

import (
	"os"
	"path/filepath"
	"strings"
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

// security-lead-rysh-code 15262 R1: private temp names follow os.CreateTemp's
// pattern rules on every OS: the last '*' is the random part, else the random
// part is appended. The Windows maker kept the '*' in the name, which
// CreateFile refuses (the gateway's ".machine-secret-*" secret was never made).
func TestTempNameFollowsCreateTempPatternRules(t *testing.T) {
	for _, c := range []struct{ pattern, want string }{
		{"x-*.y", "x-R.y"},
		{".t.tmp-", ".t.tmp-R"},
		{"a*b*c", "a*bRc"},
		{"*", "R"},
	} {
		if got := tempName(c.pattern, "R"); got != c.want {
			t.Errorf("tempName(%q) = %q, want %q", c.pattern, got, c.want)
		}
	}
}

func TestCreateTempNameHasNoStarAndPassesCheck(t *testing.T) {
	f, err := CreateTemp(t.TempDir(), "x-*.y")
	if err != nil {
		t.Fatalf("CreateTemp: %v", err)
	}
	name := f.Name()
	f.Close()
	base := filepath.Base(name)
	if strings.Contains(base, "*") || !strings.HasPrefix(base, "x-") || !strings.HasSuffix(base, ".y") || len(base) <= len("x-.y") {
		t.Errorf("CreateTemp name %q, want x-<random>.y", base)
	}
	if err := Check(name); err != nil {
		t.Errorf("Check: %v", err)
	}
}
