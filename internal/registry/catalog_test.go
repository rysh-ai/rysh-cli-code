// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// buildPkgTarballWith is buildPkgTarball with extra manifest lines.
func buildPkgTarballWith(t *testing.T, name, version, extra string) []byte {
	t.Helper()
	skill := "---\nname: " + InstallName(name) + "\n---\n\nYou are a test agent.\n"
	manifest := "name: \"" + name + "\"\nversion: \"" + version + "\"\ntype: agent\n" +
		"entry: SKILL.md\nchecksum: " + Sha256Hex([]byte(skill)) + "\n" + extra
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range []struct{ name, body string }{{"pkg/" + ManifestFile, manifest}, {"pkg/SKILL.md", skill}} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o644, Size: int64(len(f.body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// localRegistry serves index.json and the artifacts on 127.0.0.1. checksum
// overrides a package's index checksum (to tamper with it).
func localRegistry(t *testing.T, pkgs map[string][]byte, checksum map[string]string) string {
	t.Helper()
	files := map[string][]byte{}
	idx := Index{SchemaVersion: IndexSchemaVersion, Packages: map[string]IndexPackage{}}
	for name, tarball := range pkgs {
		file := InstallName(name) + "-1.0.0.tar.gz"
		files["/"+file] = tarball
		sum := Sha256Hex(tarball)
		if c, ok := checksum[name]; ok {
			sum = c
		}
		idx.Packages[name] = IndexPackage{Type: "agent", Description: "test package " + name,
			Versions: map[string]IndexVersion{"1.0.0": {URL: file, Checksum: sum}}}
	}
	raw, _ := json.Marshal(idx)
	files["/index.json"] = raw
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	if !strings.HasPrefix(srv.URL, "http://127.0.0.1:") {
		t.Fatalf("registry is not on 127.0.0.1: %s", srv.URL)
	}
	return srv.URL + "/index.json"
}

func TestInstallSpecFromLocalRegistry(t *testing.T) {
	index := localRegistry(t, map[string][]byte{"@acme/helper": buildPkgTarball(t, "@acme/helper", "1.0.0")}, nil)
	dir := t.TempDir()
	res, err := InstallSpec(index, "@acme/helper", dir, Options{})
	if err != nil {
		t.Fatalf("InstallSpec: %v", err)
	}
	if res.Name != "@acme/helper" || res.Version != "1.0.0" || res.Type != "agent" || res.Path != filepath.Join("agents", "helper") {
		t.Fatalf("result = %+v", res)
	}
	if !strings.Contains(res.Consent, "unsigned") && !strings.Contains(res.Consent, "UNVERIFIED") {
		t.Errorf("consent does not say the package is unsigned: %q", res.Consent)
	}
	if _, err := os.Stat(filepath.Join(dir, "agents", "helper", "SKILL.md")); err != nil {
		t.Fatalf("SKILL.md not installed: %v", err)
	}
	lock, _ := LoadLock(dir)
	if e, ok := lock.Packages["@acme/helper"]; !ok || e.Version != "1.0.0" {
		t.Fatalf("lock = %+v", lock.Packages)
	}
}

func TestInstallSpecSensitiveNeedsConsent(t *testing.T) {
	tarball := buildPkgTarballWith(t, "@acme/deployer", "1.0.0", "declares_env: [DEPLOY_TOKEN]\n")
	index := localRegistry(t, map[string][]byte{"@acme/deployer": tarball}, nil)
	dir := t.TempDir()
	_, err := InstallSpec(index, "@acme/deployer", dir, Options{})
	var ce *ConsentError
	if !errors.As(err, &ce) {
		t.Fatalf("err = %v, want a *ConsentError", err)
	}
	if !strings.Contains(ce.Summary, "DEPLOY_TOKEN") || ce.Manifest == nil || ce.Manifest.Name != "@acme/deployer" {
		t.Errorf("consent error = %+v", ce)
	}
	if !strings.Contains(err.Error(), "--yes") {
		t.Errorf("the CLI message changed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "agents", "deployer")); !os.IsNotExist(err) {
		t.Fatal("a package needing consent was installed without it")
	}
	if res, err := InstallSpec(index, "@acme/deployer", dir, Options{Yes: true}); err != nil || !res.Sensitive {
		t.Fatalf("install with yes: %+v %v", res, err)
	}
}

func TestInstallSpecRefusesTamperedArtifact(t *testing.T) {
	index := localRegistry(t, map[string][]byte{"@acme/helper": buildPkgTarball(t, "@acme/helper", "1.0.0")},
		map[string]string{"@acme/helper": "sha256:" + strings.Repeat("00", 32)})
	dir := t.TempDir()
	if _, err := InstallSpec(index, "@acme/helper", dir, Options{Yes: true}); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("err = %v, want a checksum refusal", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, "agents")); len(entries) != 0 {
		t.Fatal("files were written from a tampered artifact")
	}
}

func TestUninstall(t *testing.T) {
	index := localRegistry(t, map[string][]byte{"@acme/helper": buildPkgTarball(t, "@acme/helper", "1.0.0")}, nil)
	dir := t.TempDir()
	if _, err := InstallSpec(index, "@acme/helper", dir, Options{}); err != nil {
		t.Fatal(err)
	}
	if err := Uninstall(dir, "@acme/helper"); err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "agents", "helper")); !os.IsNotExist(err) {
		t.Error("the package folder is still there")
	}
	if lock, _ := LoadLock(dir); len(lock.Packages) != 0 {
		t.Errorf("lock still lists %v", lock.Packages)
	}
	if err := Uninstall(dir, "@acme/never-installed"); err == nil {
		t.Error("uninstalling a package that is not installed succeeded")
	}
}

func TestUninstallRefusesAForgedLockPath(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "precious")
	if err := os.MkdirAll(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"../precious", "agents/../precious", "precious", filepath.Join(dir, "precious"), "agents"} {
		lock := &Lock{Packages: map[string]LockEntry{"@evil/x": {Version: "1", Type: "agent", Path: p}}}
		if err := lock.Save(dir); err != nil {
			t.Fatal(err)
		}
		if err := Uninstall(dir, "@evil/x"); err == nil {
			t.Errorf("Uninstall followed a lock path %q", p)
		}
		if _, err := os.Stat(victim); err != nil {
			t.Fatalf("lock path %q deleted a folder outside the package's type folder", p)
		}
	}
}

func TestIndexURLPrecedence(t *testing.T) {
	t.Setenv("RYSH_REGISTRY_URL", "")
	if got := IndexURL(""); got != DefaultIndexURL {
		t.Errorf("default = %q", got)
	}
	if got := IndexURL(" http://127.0.0.1:1/index.json "); got != "http://127.0.0.1:1/index.json" {
		t.Errorf("config = %q", got)
	}
	t.Setenv("RYSH_REGISTRY_URL", "http://127.0.0.1:2/index.json")
	if got := IndexURL("http://127.0.0.1:1/index.json"); got != "http://127.0.0.1:2/index.json" {
		t.Errorf("env did not win: %q", got)
	}
}
