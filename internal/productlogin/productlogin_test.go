// SPDX-License-Identifier: Apache-2.0

package productlogin

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A saved sign-in loads back as it was saved; the key sits in its own
// owner-only file and never in login.yaml.
func TestSaveLoadRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "aipod")
	in := Login{URL: "https://aipod.run", WorkspaceID: "11111111-2222-3333-4444-555555555555", APIKey: "key-abc"}
	if err := Save(dir, in); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got != in {
		t.Fatalf("Load = %+v, want %+v", got, in)
	}
	y, err := os.ReadFile(filepath.Join(dir, "login.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(y), "key-abc") {
		t.Fatalf("login.yaml holds the key:\n%s", y)
	}
	for _, p := range []string{dir, filepath.Join(dir, "api_key"), filepath.Join(dir, "login.yaml")} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s mode %v, want owner-only", p, fi.Mode().Perm())
		}
	}
}

// No sign-in yet is ErrNone, which callers turn into "run <name> login".
func TestLoadNothingSavedIsErrNone(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "aipod")); !errors.Is(err, ErrNone) {
		t.Fatalf("Load(empty) err = %v, want ErrNone", err)
	}
}

// A key file others can read, or a key file that is a symlink, is refused.
func TestLoadRefusesALooseKeyFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "aipod")
	in := Login{URL: "https://aipod.run", WorkspaceID: "11111111-2222-3333-4444-555555555555", APIKey: "key-abc"}
	if err := Save(dir, in); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "api_key")
	if err := os.Chmod(key, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil {
		t.Fatal("Load accepted a key file others can read")
	}
	other := filepath.Join(t.TempDir(), "k")
	if err := os.WriteFile(other, []byte("key-abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, key); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil {
		t.Fatal("Load accepted a symlinked key file")
	}
}

// Save refuses what Load would refuse, and writes nothing: a key only goes to
// https (plain http only to this machine), and every field is needed.
func TestSaveRefusesBadInput(t *testing.T) {
	good := Login{URL: "https://aipod.run", WorkspaceID: "11111111-2222-3333-4444-555555555555", APIKey: "k"}
	for name, l := range map[string]Login{
		"plain http":   {URL: "http://aipod.run", WorkspaceID: good.WorkspaceID, APIKey: "k"},
		"no workspace": {URL: good.URL, APIKey: "k"},
		"no key":       {URL: good.URL, WorkspaceID: good.WorkspaceID},
		"key newline":  {URL: good.URL, WorkspaceID: good.WorkspaceID, APIKey: "k\nx"},
	} {
		dir := filepath.Join(t.TempDir(), "aipod")
		if err := Save(dir, l); err == nil {
			t.Errorf("%s: Save accepted it", name)
		}
		if _, err := os.Stat(filepath.Join(dir, "login.yaml")); err == nil {
			t.Errorf("%s: login.yaml was written", name)
		}
	}
}

// Each product's command signs in to its own host; the rysh builds keep theirs.
func TestDefaultServer(t *testing.T) {
	for name, want := range map[string]string{
		"aipod":  "https://aipod.run",
		"corpex": "https://corpex.cloud",
		"ry":     "https://api.rysh.ai",
		"rysh":   "https://api.rysh.ai",
	} {
		if got := DefaultServer(name); got != want {
			t.Errorf("DefaultServer(%q) = %q, want %q", name, got, want)
		}
	}
}

// corpex binding via login (sprint 0.2.36): the company binding loads back as
// saved, its key alone in an owner-only company_key and never in company.yaml;
// none saved is ErrNone; a loose key file is refused; bad input writes nothing.
func TestCompanyBindingRoundTripsOwnerOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "corpex")
	if _, err := LoadCompany(dir); !errors.Is(err, ErrNone) {
		t.Fatalf("LoadCompany(empty) err = %v, want ErrNone", err)
	}
	in := Company{ID: "c1", Name: "Acme Ltd", Slug: "acme", FQDN: "acme.corpex.cloud", Server: "https://corpex.cloud",
		WorkspaceID: "11111111-2222-3333-4444-555555555555", APIKey: "rysh_connect-key"}
	if err := SaveCompany(dir, in); err != nil {
		t.Fatal(err)
	}
	got, err := LoadCompany(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got != in {
		t.Fatalf("LoadCompany = %+v, want %+v", got, in)
	}
	y, err := os.ReadFile(filepath.Join(dir, "company.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(y), "rysh_connect-key") {
		t.Fatalf("company.yaml holds the key:\n%s", y)
	}
	for _, p := range []string{dir, filepath.Join(dir, "company_key"), filepath.Join(dir, "company.yaml")} {
		fi, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm()&0o077 != 0 || fi.Mode()&os.ModeSymlink != 0 {
			t.Errorf("%s mode %v, want owner-only and no symlink", p, fi.Mode())
		}
	}
	if err := os.Chmod(filepath.Join(dir, "company_key"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadCompany(dir); err == nil {
		t.Fatal("LoadCompany accepted a company key file others can read")
	}
	for name, c := range map[string]Company{
		"plain http": {ID: "c1", Slug: "acme", Server: "http://corpex.cloud", WorkspaceID: in.WorkspaceID, APIKey: "k"},
		"no id":      {Slug: "acme", Server: in.Server, WorkspaceID: in.WorkspaceID, APIKey: "k"},
		"no key":     {ID: "c1", Slug: "acme", Server: in.Server, WorkspaceID: in.WorkspaceID},
		"no ws":      {ID: "c1", Slug: "acme", Server: in.Server, APIKey: "k"},
	} {
		d := filepath.Join(t.TempDir(), "corpex")
		if err := SaveCompany(d, c); err == nil {
			t.Errorf("%s: SaveCompany accepted it", name)
		}
		if _, err := os.Stat(filepath.Join(d, "company.yaml")); err == nil {
			t.Errorf("%s: company.yaml was written", name)
		}
	}
}
