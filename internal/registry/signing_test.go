// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The project trust file (design 126 §3.3): a malformed line fails the load
// (no partial trust), a reserved namespace line is ignored with a warning,
// comments and blank lines are skipped, and a key is trusted only for the
// namespaces its lines name.
func TestLoadTrustFile(t *testing.T) {
	pub, _ := sigTestKey(t)
	key := hex.EncodeToString(pub)
	for _, tc := range []struct {
		label, body string
		wantErr     bool
		wantWarn    int
		wantNS      []string
	}{
		{"comments and blanks", "# keys\n\n" + key + " @acme team key\n", false, 0, []string{"@acme"}},
		{"two namespaces", key + " @acme\n" + key + " @beta\n", false, 0, []string{"@acme", "@beta"}},
		{"reserved @rysh ignored", key + " @rysh\n", false, 1, nil},
		{"reserved @verified ignored", key + " @verified\n" + key + " @acme\n", false, 1, []string{"@acme"}},
		{"no namespace", key + "\n", true, 0, nil},
		{"short key", key[:62] + " @acme\n", true, 0, nil},
		{"not hex", strings.Repeat("zz", 32) + " @acme\n", true, 0, nil},
		{"namespace without @", key + " acme\n", true, 0, nil},
		{"namespace with a slash", key + " @acme/x\n", true, 0, nil},
	} {
		t.Run(tc.label, func(t *testing.T) {
			ryshDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(ryshDir, TrustFile), []byte(tc.body), 0o644); err != nil {
				t.Fatal(err)
			}
			ts, warns, err := LoadTrust(ryshDir)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want an error for %q", tc.body)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadTrust: %v", err)
			}
			if len(warns) != tc.wantWarn {
				t.Errorf("warnings = %q, want %d", warns, tc.wantWarn)
			}
			k := ts[KeyID(pub)]
			for _, ns := range []string{"@acme", "@beta", "@rysh", "@verified"} {
				want := false
				for _, w := range tc.wantNS {
					want = want || w == ns
				}
				if k.namespaces[ns] != want {
					t.Errorf("key trusted for %s = %v, want %v", ns, k.namespaces[ns], want)
				}
			}
		})
	}
}

// No trust file is no extra trust, not an error.
func TestLoadTrustWithoutFile(t *testing.T) {
	ts, warns, err := LoadTrust(t.TempDir())
	if err != nil || len(warns) != 0 || len(ts) != len(builtinTrustRoots) {
		t.Fatalf("LoadTrust without a file = %v, %q, %v", ts, warns, err)
	}
}

// Design 126 §4.4: an unsigned package with a symlink is refused too, so
// copyTree never copies the symlink's target into .rysh.
func TestUnsignedPackageWithSymlinkRefused(t *testing.T) {
	const name = "@acme/helper"
	dir := sigTestWritePkg(t, name, "1.0.0")
	secret := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(secret, []byte("not part of the package\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, "notes.md")); err != nil {
		t.Fatal(err)
	}
	ryshDir := t.TempDir()
	if _, _, err := InstallFromDir(dir, ryshDir, Options{Yes: true, Force: true}); err == nil {
		t.Error("an unsigned package with a symlink installed")
	}
	sigTestNothingInstalled(t, ryshDir, name)
	if left, _ := filepath.Glob(filepath.Join(ryshDir, ".pkg-stage-*")); len(left) != 0 {
		t.Errorf("staging left behind: %v", left)
	}
}

// security-lead 15416 MED-1: installing from a directory that holds the rysh
// dir is refused even when either path reaches it through a symlink, so
// .rysh (web login, lock, keys) is never copied into a package folder and the
// copy never walks into its own staging directory.
func TestInstallRefusesSourceHoldingRyshDirViaSymlink(t *testing.T) {
	const name = "@acme/helper"
	project := sigTestWritePkg(t, name, "1.0.0")
	ryshDir := filepath.Join(project, ".rysh")
	if err := os.MkdirAll(ryshDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ryshDir, "web-login"), []byte("not for packages\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	links := t.TempDir()
	srcLink := filepath.Join(links, "pkg")
	ryshLink := filepath.Join(links, "rysh")
	if err := os.Symlink(project, srcLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(ryshDir, ryshLink); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ label, src, rysh string }{
		{"plain paths", project, ryshDir},
		{"source through a symlink", srcLink, ryshDir},
		{"rysh dir through a symlink", project, ryshLink},
		{"both through symlinks", srcLink, ryshLink},
	} {
		t.Run(tc.label, func(t *testing.T) {
			// Refused before any copy: on old code the copy walks into its own
			// stage and stops only at the path length limit, which is luck, not
			// a refusal.
			_, _, err := InstallFromDir(tc.src, tc.rysh, Options{Yes: true, Force: true})
			if err == nil || !strings.Contains(err.Error(), "is inside the package directory") {
				t.Errorf("SECURITY: want the refusal for a source that holds the rysh dir, got %v", err)
			}
			sigTestNothingInstalled(t, ryshDir, name)
			if left, _ := filepath.Glob(filepath.Join(ryshDir, ".pkg-stage-*")); len(left) != 0 {
				t.Errorf("staging left behind: %v", left)
			}
		})
	}
}

// A refused install leaves no staging directory and keeps the installed
// version's files; an accepted update replaces the folder (no stale files).
func TestInstallStagingLeavesNothingAndReplaces(t *testing.T) {
	const name = "@acme/helper"
	ryshDir := t.TempDir()
	v1 := sigTestWritePkg(t, name, "1.0.0")
	if err := os.WriteFile(filepath.Join(v1, "old.md"), []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InstallFromDir(v1, ryshDir, Options{}); err != nil {
		t.Fatalf("1.0.0: %v", err)
	}
	bad := sigTestWritePkg(t, name, "1.0.1")
	if err := os.WriteFile(filepath.Join(bad, SigFile), []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InstallFromDir(bad, ryshDir, Options{Force: true}); err == nil {
		t.Fatal("a broken signature installed")
	}
	if _, err := os.Stat(filepath.Join(ryshDir, "agents", "helper", "old.md")); err != nil {
		t.Errorf("the refused install touched the installed version: %v", err)
	}
	v2 := sigTestWritePkg(t, name, "1.1.0")
	if _, _, err := InstallFromDir(v2, ryshDir, Options{}); err != nil {
		t.Fatalf("1.1.0: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ryshDir, "agents", "helper", "old.md")); !os.IsNotExist(err) {
		t.Errorf("a file of the old version survived the update (stat err %v)", err)
	}
	if left, _ := filepath.Glob(filepath.Join(ryshDir, ".pkg-stage-*")); len(left) != 0 {
		t.Errorf("staging left behind: %v", left)
	}
}

// The package's own DigestFiles/SignFiles agree with the test's copy of the
// design text, so a package signed by registry-index verifies at install.
func TestSignFilesMatchesDesignDigest(t *testing.T) {
	const name, version = "@acme/helper", "1.0.0"
	pub, priv := sigTestKey(t)
	dir := sigTestWritePkg(t, name, version)
	files, err := readPkgFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DigestFiles(name, version, files)
	if err != nil {
		t.Fatal(err)
	}
	if want := sigTestDigest(t, dir, name, version); hex.EncodeToString(got) != hex.EncodeToString(want) {
		t.Fatalf("DigestFiles = %x, design digest = %x", got, want)
	}
	sig, err := SignFiles(name, version, files, priv)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, SigFile), sig, 0o644); err != nil {
		t.Fatal(err)
	}
	ryshDir := t.TempDir()
	sigTestTrust(t, ryshDir, pub, "@acme")
	m, _, err := InstallFromDir(dir, ryshDir, Options{})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if m.Signer() != KeyID(pub) {
		t.Fatalf("signer = %q, want %s", m.Signer(), KeyID(pub))
	}
}
