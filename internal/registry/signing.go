// SPDX-License-Identifier: Apache-2.0

package registry

// Registry package signatures (design 126, B7-SIG). A package carries a
// detached ed25519 signature, rysh.pkg.sig, next to its manifest. It covers
// every regular file of the package, so what an agent later reads from its
// folder is what the signer signed. Verification happens at install, over the
// staged copy that is about to be moved into place (InstallFromDir).
//
// Trust is decided by keys rysh already has, scoped by namespace: the built-in
// keys (trustroots.go) are the only source for the reserved namespaces @rysh
// and @verified; a project's <rysh dir>/registry-keys may add keys for any
// other namespace. The signature file carries its public key, but that never
// makes the key trusted.
//
// Verdicts (the only four):
//   - no rysh.pkg.sig               → SigUnsigned:  install as before
//   - valid, key not trusted for ns → SigCommunity: install as unsigned, name the key
//   - valid, key trusted for ns     → SigVerified:  install, lock records the signer
//   - present but broken            → SigInvalid:   refuse, also with --force

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// SigFile is the detached signature shipped next to the manifest.
	SigFile = "rysh.pkg.sig"
	// TrustFile lists the project's extra trusted keys, under the rysh dir:
	// "<64 hex public key> <@namespace> [comment]" per line, '#' lines ignored.
	TrustFile = "registry-keys"

	sigAlgo        = "ed25519"
	seedKeyPrefix  = "rysh-ed25519-seed:" // private-key file format: prefix + hex(32-byte seed), as rysh channel keygen
	digestPreamble = "rysh-registry-package-digest-v1"
)

// reservedNamespaces take keys from the built-in trust roots only.
var reservedNamespaces = map[string]bool{"@rysh": true, "@verified": true}

// SignatureFile is the JSON content of rysh.pkg.sig.
type SignatureFile struct {
	Algo      string `json:"algo"`       // "ed25519"
	KeyID     string `json:"key_id"`     // KeyID(public key)
	PublicKey string `json:"public_key"` // hex, 32 bytes
	Signature string `json:"signature"`  // hex, over PackageDigest
}

// SigStatus is the install-time signature verdict.
type SigStatus int

const (
	SigUnsigned SigStatus = iota
	SigCommunity
	SigVerified
	SigInvalid
)

// VerifyResult is a verdict plus the key id (when a signature parsed), the
// namespace it was checked for, and the reason for SigInvalid.
type VerifyResult struct {
	Status    SigStatus
	KeyID     string
	Namespace string
	Reason    string
}

// KeyID is the first 16 hex chars of sha256 over the raw public key (the same
// id rysh channel signing uses).
func KeyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:8])
}

// Namespace returns "@ns" for "@ns/name", or "" for a name without one.
func Namespace(pkgName string) string {
	if !strings.HasPrefix(pkgName, "@") {
		return ""
	}
	i := strings.Index(pkgName, "/")
	if i <= 1 {
		return ""
	}
	return pkgName[:i]
}

// PkgFile is one regular file of a package: its slash path relative to the
// manifest's directory, and its bytes.
type PkgFile struct {
	Rel  string
	Data []byte
}

// unsafeName reports a character that would break the digest's line framing
// or a terminal: any control character (newline and 0x1f included) or DEL.
func unsafeName(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// DigestFiles is design 126 §3.2: sha256 over a preamble, the name, the
// version, and one "file=<path>\x1f<sha256>" line per file sorted by path.
// rysh.pkg.sig is left out. A name, version or path with a control character
// is refused, so a field cannot forge a line.
func DigestFiles(name, version string, files []PkgFile) ([]byte, error) {
	if unsafeName(name) || unsafeName(version) {
		return nil, fmt.Errorf("package name or version has a control character")
	}
	sorted := make([]PkgFile, 0, len(files))
	for _, f := range files {
		if f.Rel == SigFile {
			continue
		}
		if unsafeName(f.Rel) {
			return nil, fmt.Errorf("package path %q has a control character", f.Rel)
		}
		sorted = append(sorted, f)
	}
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Rel < sorted[j].Rel })
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n", digestPreamble)
	fmt.Fprintf(&b, "name=%s\n", name)
	fmt.Fprintf(&b, "version=%s\n", version)
	for i, f := range sorted {
		if i > 0 && sorted[i-1].Rel == f.Rel {
			return nil, fmt.Errorf("package path %q appears twice", f.Rel)
		}
		s := sha256.Sum256(f.Data)
		fmt.Fprintf(&b, "file=%s\x1f%s\n", f.Rel, hex.EncodeToString(s[:]))
	}
	sum := sha256.Sum256([]byte(b.String()))
	return sum[:], nil
}

// readPkgFiles reads every regular file under dir. Any other entry (symlink,
// device, fifo, socket) is an error: it is neither signed nor installed.
func readPkgFiles(dir string) ([]PkgFile, error) {
	var out []PkgFile
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		switch {
		case d.IsDir():
			return nil
		case !d.Type().IsRegular():
			return fmt.Errorf("package entry %q is not a regular file or directory; refusing it", rel)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out = append(out, PkgFile{Rel: rel, Data: data})
		return nil
	})
	return out, err
}

// SignFiles signs a package's files and returns the rysh.pkg.sig bytes.
func SignFiles(name, version string, files []PkgFile, priv ed25519.PrivateKey) ([]byte, error) {
	digest, err := DigestFiles(name, version, files)
	if err != nil {
		return nil, err
	}
	pub := priv.Public().(ed25519.PublicKey)
	return json.Marshal(SignatureFile{
		Algo:      sigAlgo,
		KeyID:     KeyID(pub),
		PublicKey: hex.EncodeToString(pub),
		Signature: hex.EncodeToString(ed25519.Sign(priv, digest)),
	})
}

// LoadSigningKey reads a private key seed file ("rysh-ed25519-seed:<hex>",
// the format rysh channel keygen writes). The path comes from a flag; the
// seed never goes through argv or a log.
func LoadSigningKey(path string) (ed25519.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("signing key: %w", err)
	}
	s := strings.TrimSpace(string(data))
	if !strings.HasPrefix(s, seedKeyPrefix) {
		return nil, fmt.Errorf("signing key: %s is not a rysh signing key", path)
	}
	seed, err := hex.DecodeString(strings.TrimPrefix(s, seedKeyPrefix))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("signing key: %s has a malformed seed", path)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// TrustSet maps a key id to its public key and the namespaces it may sign.
type TrustSet map[string]trustedKey

type trustedKey struct {
	pub        ed25519.PublicKey
	namespaces map[string]bool
}

func (ts TrustSet) add(pub ed25519.PublicKey, ns string) {
	id := KeyID(pub)
	k, ok := ts[id]
	if !ok {
		k = trustedKey{pub: pub, namespaces: map[string]bool{}}
	}
	k.namespaces[ns] = true
	ts[id] = k
}

// LoadTrust returns the built-in keys plus the project's TrustFile under
// ryshDir. A line for a reserved namespace is ignored with a warning; a
// malformed line is an error (no partial trust).
func LoadTrust(ryshDir string) (TrustSet, []string, error) {
	ts := TrustSet{}
	for _, r := range builtinTrustRoots {
		pub, err := hex.DecodeString(r.PublicKey)
		if err != nil || len(pub) != ed25519.PublicKeySize {
			return nil, nil, fmt.Errorf("built-in registry key %q is malformed", r.PublicKey)
		}
		for _, ns := range r.Namespaces {
			ts.add(ed25519.PublicKey(pub), ns)
		}
	}
	path := filepath.Join(ryshDir, TrustFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return ts, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", path, err)
	}
	var warnings []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 2 {
			return nil, nil, fmt.Errorf("%s line %d: want \"<hex public key> <@namespace> [comment]\"", TrustFile, n)
		}
		pub, err := hex.DecodeString(f[0])
		if err != nil || len(pub) != ed25519.PublicKeySize {
			return nil, nil, fmt.Errorf("%s line %d: the public key is not 64 hex characters", TrustFile, n)
		}
		ns := f[1]
		if Namespace(ns+"/x") != ns {
			return nil, nil, fmt.Errorf("%s line %d: %q is not a namespace like @acme", TrustFile, n, ns)
		}
		if reservedNamespaces[ns] {
			warnings = append(warnings, fmt.Sprintf("%s line %d: keys for %s come only from rysh itself; line ignored", TrustFile, n, ns))
			continue
		}
		ts.add(ed25519.PublicKey(pub), ns)
	}
	if err := sc.Err(); err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", path, err)
	}
	return ts, warnings, nil
}

// verifyPackage checks dir's rysh.pkg.sig against m's name and version and
// the files in dir.
func verifyPackage(dir string, m *Manifest, ts TrustSet) VerifyResult {
	ns := Namespace(m.Name)
	raw, err := os.ReadFile(filepath.Join(dir, SigFile))
	if errors.Is(err, fs.ErrNotExist) {
		return VerifyResult{Status: SigUnsigned, Namespace: ns}
	}
	bad := func(format string, a ...any) VerifyResult {
		return VerifyResult{Status: SigInvalid, Namespace: ns, Reason: fmt.Sprintf(format, a...)}
	}
	if err != nil {
		return bad("read %s: %v", SigFile, err)
	}
	var sf SignatureFile
	if err := json.Unmarshal(raw, &sf); err != nil {
		return bad("%s is not valid JSON", SigFile)
	}
	if sf.Algo != sigAlgo {
		return bad("algo %q is not %s", sf.Algo, sigAlgo)
	}
	pub, err := hex.DecodeString(sf.PublicKey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return bad("public_key is not 64 hex characters")
	}
	if sf.KeyID != KeyID(pub) {
		return bad("key_id %q does not match the public key", sf.KeyID)
	}
	sig, err := hex.DecodeString(sf.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return bad("signature is not 128 hex characters")
	}
	files, err := readPkgFiles(dir)
	if err != nil {
		return bad("%v", err)
	}
	digest, err := DigestFiles(m.Name, m.Version, files)
	if err != nil {
		return bad("%v", err)
	}
	if !ed25519.Verify(pub, digest, sig) {
		return bad("the package files do not match the signature")
	}
	id := KeyID(pub)
	if k, ok := ts[id]; ok && k.namespaces[ns] && bytes.Equal(k.pub, pub) {
		return VerifyResult{Status: SigVerified, KeyID: id, Namespace: ns}
	}
	return VerifyResult{Status: SigCommunity, KeyID: id, Namespace: ns}
}

// trustLine is the consent summary's trust line for a verdict. A package
// without rysh.pkg.sig keeps today's text, including the UNVERIFIED line for
// a manifest signature field (that field is never a signature).
func (m *Manifest) trustLine() string {
	switch m.trust.Status {
	case SigVerified:
		return "verified: key " + m.trust.KeyID + " for " + m.trust.Namespace
	case SigCommunity:
		return "signed by untrusted key " + m.trust.KeyID + " (treated as unsigned)"
	}
	if m.Signature != "" {
		// Never render this as plain "signed": the field is an unverified
		// author claim, not a signature.
		return "signature present but UNVERIFIED (checksum-only)"
	}
	return "unsigned (checksum-only)"
}

// Signer is the key id of a verified rysh.pkg.sig, or "" when the package was
// unsigned, community-signed or not checked.
func (m *Manifest) Signer() string {
	if m.trust.Status == SigVerified {
		return m.trust.KeyID
	}
	return ""
}
