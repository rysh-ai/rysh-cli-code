// SPDX-License-Identifier: Apache-2.0

package web

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"encoding/hex"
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
		// 15881 F-1: served under the full name (scope kept, no slash), so @acme/signed and @other/signed never
		// share one file (InstallName drops the scope, and the second tarball then failed its checksum with a 422).
		file := strings.NewReplacer("@", "", "/", "--").Replace(name) + ".tar.gz"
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

// SKILL-STORE: every row says what rysh knows about its signature, from the
// install's verdict in the lock. The index is only a pointer (design 126
// decision 1), so a package that is not installed is "unchecked": its
// rysh.pkg.sig is verified when it is installed, never from the index.
func TestPackagesListCarriesSignatureVerdict(t *testing.T) {
	index := packagesRegistry(t, map[string]testPkg{
		"@acme/helper":   {tarball: pkgTarball(t, "@acme/helper", "")},
		"@acme/reviewer": {tarball: pkgTarball(t, "@acme/reviewer", "")},
		"@acme/fresh":    {tarball: pkgTarball(t, "@acme/fresh", "")},
	})
	r, dir := newPackagesTestServer(t, index, true)
	for _, spec := range []string{"@acme/helper", "@acme/reviewer"} {
		if w := postJSON(t, r, "/api/packages/install", map[string]any{"spec": spec}); w.Code != 200 {
			t.Fatalf("install %s = %d %s", spec, w.Code, w.Body)
		}
	}
	// The reviewer was installed with a verified rysh.pkg.sig: the lock records
	// the signer (registry.InstallFromDir), and that is all the list reads.
	lock, err := registry.LoadLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := lock.Packages["@acme/reviewer"]
	e.Signer = "k1"
	lock.Packages["@acme/reviewer"] = e
	if err := lock.Save(dir); err != nil {
		t.Fatal(err)
	}

	type row struct{ Name, Trust, Signer string }
	want := map[string]row{
		"@acme/helper":   {"@acme/helper", "unsigned", ""},
		"@acme/reviewer": {"@acme/reviewer", "signed", "k1"},
		"@acme/fresh":    {"@acme/fresh", "unchecked", ""},
	}
	var list struct{ Packages []row }
	if code := pkgGetJSON(t, r, "/api/packages?q=acme", &list); code != 200 || len(list.Packages) != 3 {
		t.Fatalf("search = %d %+v", code, list)
	}
	for _, got := range list.Packages {
		if got != want[got.Name] {
			t.Errorf("search row %+v, want %+v", got, want[got.Name])
		}
	}
	var installed struct{ Packages []row }
	if code := pkgGetJSON(t, r, "/api/packages/installed", &installed); code != 200 || len(installed.Packages) != 2 {
		t.Fatalf("installed = %d %+v", code, installed)
	}
	for _, got := range installed.Packages {
		if got != want[got.Name] {
			t.Errorf("installed row %+v, want %+v", got, want[got.Name])
		}
	}
}

// security-lead-rysh-code 15722 C-1 (SKILL-STORE): the consent reply carries
// the verdict on the archive being consented to, so the app can say whether
// THIS version is signed. Only a key trusted for the namespace makes
// "signed"; an untrusted signature and no signature are both "unsigned".
func TestPackagesConsentCarriesTheVerdict(t *testing.T) {
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(i + 1)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	signedTarball := func(name string) []byte {
		skill := "---\nname: " + registry.InstallName(name) + "\n---\n\nYou are a test agent.\n"
		manifest := "name: \"" + name + "\"\nversion: \"1.0.0\"\ntype: agent\nentry: SKILL.md\nchecksum: " +
			registry.Sha256Hex([]byte(skill)) + "\ndeclares_env: [DEPLOY_TOKEN]\n"
		files := []registry.PkgFile{{Rel: registry.ManifestFile, Data: []byte(manifest)}, {Rel: "SKILL.md", Data: []byte(skill)}}
		sig, err := registry.SignFiles(name, "1.0.0", files, priv)
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		for _, f := range append(files, registry.PkgFile{Rel: registry.SigFile, Data: sig}) {
			_ = tw.WriteHeader(&tar.Header{Name: "pkg/" + f.Rel, Mode: 0o644, Size: int64(len(f.Data))})
			_, _ = tw.Write(f.Data)
		}
		_ = tw.Close()
		_ = gz.Close()
		return buf.Bytes()
	}
	index := packagesRegistry(t, map[string]testPkg{
		"@acme/plain":   {tarball: pkgTarball(t, "@acme/plain", "declares_env: [DEPLOY_TOKEN]\n")},
		"@acme/signed":  {tarball: signedTarball("@acme/signed")},
		"@other/signed": {tarball: signedTarball("@other/signed")},
	})
	r, dir := newPackagesTestServer(t, index, true)
	if err := os.WriteFile(filepath.Join(dir, registry.TrustFile), []byte(hex.EncodeToString(pub)+" @acme test key\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for spec, want := range map[string][2]string{
		"@acme/plain":   {"unsigned", ""},
		"@acme/signed":  {"signed", registry.KeyID(pub)},
		"@other/signed": {"unsigned", ""}, // a key not trusted for @other
	} {
		w := postJSON(t, r, "/api/packages/install", map[string]any{"spec": spec})
		var body map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != http.StatusConflict || body["needs_consent"] != true {
			t.Fatalf("%s: first install = %d %s", spec, w.Code, w.Body)
		}
		signer, hasSigner := body["signer"]
		if body["trust"] != want[0] || (want[1] == "" && hasSigner) || (want[1] != "" && signer != want[1]) {
			t.Errorf("%s: consent verdict trust=%v signer=%v, want %q %q", spec, body["trust"], signer, want[0], want[1])
		}
	}
}
