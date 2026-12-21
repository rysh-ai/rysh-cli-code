// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/registry"
)

// registry-index -sign-key (design 126 §4.5): every shipped package carries
// rysh.pkg.sig over the files as shipped (the stamped manifest included), the
// client verifies it, a stale rysh.pkg.sig in the source is never shipped, and
// without a key the output stays unsigned.
func TestBuildSignsWhatItShips(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	pkg := filepath.Join(src, "helper")
	if err := os.MkdirAll(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	for f, body := range map[string]string{
		registry.ManifestFile: "name: \"@acme/helper\"\nversion: \"1.0.0\"\ntype: agent\nentry: SKILL.md\n",
		"SKILL.md":            "---\nname: helper\n---\n\nYou are a test agent.\n",
		registry.SigFile:      "stale, from an earlier build",
	} {
		if err := os.WriteFile(filepath.Join(pkg, f), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	for _, signed := range []bool{true, false} {
		out := t.TempDir()
		var key ed25519.PrivateKey
		if signed {
			key = priv
		}
		if err := build(src, out, "", key); err != nil {
			t.Fatalf("build (signed=%v): %v", signed, err)
		}
		ryshDir := t.TempDir()
		trust := hex.EncodeToString(pub) + " @acme\n"
		if err := os.WriteFile(filepath.Join(ryshDir, registry.TrustFile), []byte(trust), 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := registry.InstallSpec(filepath.Join(out, "index.json"), "@acme/helper", ryshDir, registry.Options{})
		if err != nil {
			t.Fatalf("install (signed=%v): %v", signed, err)
		}
		if signed {
			if res.Signer != registry.KeyID(pub) || !strings.Contains(res.Consent, "verified: key "+registry.KeyID(pub)) {
				t.Errorf("signed build: signer %q, consent:\n%s", res.Signer, res.Consent)
			}
		} else {
			if res.Signer != "" || !strings.Contains(res.Consent, "unsigned (checksum-only)") {
				t.Errorf("unsigned build: signer %q, consent:\n%s", res.Signer, res.Consent)
			}
		}
	}
	if b, _ := os.ReadFile(filepath.Join(pkg, registry.SigFile)); string(b) != "stale, from an earlier build" {
		t.Errorf("build wrote into the source tree: %s = %q", registry.SigFile, b)
	}
}
