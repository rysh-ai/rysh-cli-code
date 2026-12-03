// SPDX-License-Identifier: Apache-2.0

package web

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/registry"
)

func pkgTarball(t *testing.T, name, extra string) []byte {
	t.Helper()
	skill := "---\nname: " + registry.InstallName(name) + "\n---\n\nYou are a test agent.\n"
	manifest := "name: \"" + name + "\"\nversion: \"1.0.0\"\ntype: agent\nentry: SKILL.md\nchecksum: " +
		registry.Sha256Hex([]byte(skill)) + "\n" + extra
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range []struct{ name, body string }{{"pkg/" + registry.ManifestFile, manifest}, {"pkg/SKILL.md", skill}} {
		_ = tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o644, Size: int64(len(f.body))})
		_, _ = tw.Write([]byte(f.body))
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

type testPkg struct {
	tarball     []byte
	description string
	checksum    string // "" = the real one
}

// packagesRegistry serves a registry on 127.0.0.1 and returns its index URL.
func packagesRegistry(t *testing.T, pkgs map[string]testPkg) string {
	t.Helper()
	files := map[string][]byte{}
	idx := registry.Index{SchemaVersion: registry.IndexSchemaVersion, Packages: map[string]registry.IndexPackage{}}
	for name, p := range pkgs {
		file := registry.InstallName(name) + ".tar.gz"
		files["/"+file] = p.tarball
		sum := registry.Sha256Hex(p.tarball)
		if p.checksum != "" {
			sum = p.checksum
		}
		idx.Packages[name] = registry.IndexPackage{Type: "agent", Description: p.description,
			Versions: map[string]registry.IndexVersion{"1.0.0": {URL: file, Checksum: sum}}}
	}
	raw, _ := json.Marshal(idx)
	files["/index.json"] = raw
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := files[r.URL.Path]; ok {
			_, _ = w.Write(b)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	if !strings.HasPrefix(srv.URL, "http://127.0.0.1:") {
		t.Fatalf("registry not on 127.0.0.1: %s", srv.URL)
	}
	return srv.URL + "/index.json"
}

func newPackagesTestServer(t *testing.T, index string, control bool) (*gin.Engine, string) {
	t.Helper()
	nc := startInProcessNATS(t)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	s := NewServer(23232, "test-session", pub, nc, pub.Codecs())
	s.SetControl(control)
	dir := t.TempDir()
	if index != "" {
		s.SetPackages(dir, index)
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	s.registerPackagesAPI(r)
	return r, dir
}

func pkgGetJSON(t *testing.T, r *gin.Engine, path string, out any) int {
	t.Helper()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	if out != nil {
		_ = json.Unmarshal(w.Body.Bytes(), out)
	}
	return w.Code
}

type pkgRow struct {
	Name, Latest, Type, Description, Installed string
}

func TestPackagesSearchInstallUninstall(t *testing.T) {
	index := packagesRegistry(t, map[string]testPkg{
		"@acme/helper": {tarball: pkgTarball(t, "@acme/helper", ""), description: "Helps \u202ewith\x1b[31m things " + strings.Repeat("x", 400)},
	})
	r, dir := newPackagesTestServer(t, index, true)

	var list struct{ Packages []pkgRow }
	if code := pkgGetJSON(t, r, "/api/packages?q=helper", &list); code != 200 || len(list.Packages) != 1 {
		t.Fatalf("search = %d %+v", code, list)
	}
	row := list.Packages[0]
	if row.Name != "@acme/helper" || row.Latest != "1.0.0" || row.Installed != "" {
		t.Fatalf("row = %+v", row)
	}
	if strings.ContainsAny(row.Description, "\u202e\x1b") || len([]rune(row.Description)) > 300 {
		t.Errorf("description not cleaned/capped: %q", row.Description)
	}

	w := postJSON(t, r, "/api/packages/install", map[string]any{"spec": "@acme/helper"})
	if w.Code != 200 {
		t.Fatalf("install = %d %s", w.Code, w.Body)
	}
	var res struct {
		Installed struct {
			Name, Version, Type, Path, Consent, Next string
			Sensitive                                bool
		}
	}
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if res.Installed.Name != "@acme/helper" || res.Installed.Next != "##agent spawn helper" || strings.Contains(strings.ToLower(res.Installed.Consent), " verified") {
		t.Errorf("install result = %+v", res.Installed)
	}
	if _, err := os.Stat(filepath.Join(dir, "agents", "helper", "SKILL.md")); err != nil {
		t.Fatalf("not installed: %v", err)
	}
	if pkgGetJSON(t, r, "/api/packages?q=helper", &list); list.Packages[0].Installed != "1.0.0" {
		t.Errorf("search does not mark it installed: %+v", list.Packages[0])
	}
	var installed struct{ Packages []pkgRow }
	if code := pkgGetJSON(t, r, "/api/packages/installed", &installed); code != 200 || len(installed.Packages) != 1 || installed.Packages[0].Name != "@acme/helper" {
		t.Errorf("installed = %d %+v", code, installed)
	}

	if w := postJSON(t, r, "/api/packages/uninstall", map[string]any{"name": "@acme/helper"}); w.Code != 200 {
		t.Fatalf("uninstall = %d %s", w.Code, w.Body)
	}
	if _, err := os.Stat(filepath.Join(dir, "agents", "helper")); !os.IsNotExist(err) {
		t.Error("uninstall left the folder")
	}
}

func TestPackagesInstallNeedsConsent(t *testing.T) {
	index := packagesRegistry(t, map[string]testPkg{
		"@acme/deployer": {tarball: pkgTarball(t, "@acme/deployer", "declares_env: [DEPLOY_TOKEN]\n")},
	})
	r, dir := newPackagesTestServer(t, index, true)
	w := postJSON(t, r, "/api/packages/install", map[string]any{"spec": "@acme/deployer"})
	var body struct {
		NeedsConsent bool `json:"needs_consent"`
		Consent      string
		Spec         string
		Version      string
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != http.StatusConflict || !body.NeedsConsent || !strings.Contains(body.Consent, "DEPLOY_TOKEN") {
		t.Fatalf("first install = %d %s", w.Code, w.Body)
	}
	// The consent names the exact version it was read from, so the client can
	// pin the second request to it (desktop K1): consent for A never installs B.
	if body.Spec != "@acme/deployer@1.0.0" || body.Version != "1.0.0" {
		t.Errorf("consent is not bound to a version: spec %q version %q", body.Spec, body.Version)
	}
	if _, err := os.Stat(filepath.Join(dir, "agents", "deployer")); !os.IsNotExist(err) {
		t.Fatal("installed before consent")
	}
	if w := postJSON(t, r, "/api/packages/install", map[string]any{"spec": "@acme/deployer", "yes": true}); w.Code != 200 {
		t.Fatalf("install with yes = %d %s", w.Code, w.Body)
	}
}

func TestPackagesInstallRefusesTamperedEvenWithForce(t *testing.T) {
	index := packagesRegistry(t, map[string]testPkg{
		"@acme/helper": {tarball: pkgTarball(t, "@acme/helper", ""), checksum: "sha256:" + strings.Repeat("00", 32)},
	})
	r, dir := newPackagesTestServer(t, index, true)
	w := postJSON(t, r, "/api/packages/install", map[string]any{"spec": "@acme/helper", "yes": true, "force": true})
	if w.Code == 200 || !strings.Contains(w.Body.String(), "checksum") {
		t.Fatalf("tampered install = %d %s", w.Code, w.Body)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, "agents")); len(entries) != 0 {
		t.Fatal("files written from a tampered artifact")
	}
}

func TestPackagesMutationsNeedControlMode(t *testing.T) {
	index := packagesRegistry(t, map[string]testPkg{"@acme/helper": {tarball: pkgTarball(t, "@acme/helper", "")}})
	r, dir := newPackagesTestServer(t, index, false)
	if code := pkgGetJSON(t, r, "/api/packages", nil); code != 200 {
		t.Errorf("read without control = %d, want 200", code)
	}
	if w := postJSON(t, r, "/api/packages/install", map[string]any{"spec": "@acme/helper", "yes": true}); w.Code != http.StatusForbidden {
		t.Errorf("install without control = %d, want 403", w.Code)
	}
	if w := postJSON(t, r, "/api/packages/uninstall", map[string]any{"name": "@acme/helper"}); w.Code != http.StatusForbidden {
		t.Errorf("uninstall without control = %d, want 403", w.Code)
	}
	if _, err := os.Stat(filepath.Join(dir, "agents")); !os.IsNotExist(err) {
		t.Error("something was installed without control mode")
	}
}

func TestPackagesNotConfigured(t *testing.T) {
	r, _ := newPackagesTestServer(t, "", true)
	if code := pkgGetJSON(t, r, "/api/packages", nil); code != http.StatusServiceUnavailable {
		t.Errorf("unconfigured search = %d, want 503", code)
	}
}
