// SPDX-License-Identifier: Apache-2.0

// Package registry implements the client side of the rysh agent registry
// (design 005): install .md agents / loops / recipes / humanoids into a
// project's .rysh/ tree, reproducibly (lockfile) and with install-time consent
// (declared tools / channels / env are shown before anything is written).
//
// Format is open, service is private (npm model). This package is the open
// client. The manifest is `rysh.pkg.yaml` (YAML for consistency with the rest
// of rysh's config; the design's TOML sketch is translated to YAML here).
package registry

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/rysh-ai/rysh-cli-code/internal/mcp"
)

// ManifestFile is the per-package manifest name.
const ManifestFile = "rysh.pkg.yaml"

// LockFile is the reproducibility lockfile, written under .rysh/.
const LockFile = "rysh.lock"

// Manifest describes a package (open spec).
type Manifest struct {
	Name             string   `yaml:"name"`              // e.g. "@rysh/code-reviewer"
	Version          string   `yaml:"version"`           // semver
	Type             string   `yaml:"type"`              // agent|loop|recipe|humanoid|mcp
	Description      string   `yaml:"description"`       // one-liner for search/index page
	Entry            string   `yaml:"entry"`             // primary file, e.g. "SKILL.md"
	MinRysh          string   `yaml:"min_rysh"`          // minimum rysh version
	Checksum         string   `yaml:"checksum"`          // sha256:... over Entry
	DeclaresTools    []string `yaml:"declares_tools"`    // tools the skill uses
	DeclaresChannels []string `yaml:"declares_channels"` // humanoid channels
	DeclaresEnv      []string `yaml:"declares_env"`      // ${ENV} vars referenced
	Signature        string   `yaml:"signature"`         // an author claim, never verified: the signature is rysh.pkg.sig (signing.go)

	trust  VerifyResult // the install's verdict on rysh.pkg.sig (InstallFromDir)
	server *mcpServer   // type mcp: the checked server definition (InstallFromDir)
	// mcpUpgrade: this mcp package is installed already; the install ends its approve (15824 MED-1).
	mcpUpgrade bool
}

// ParseManifest parses and validates a manifest.
func ParseManifest(data []byte) (*Manifest, error) {
	var m Manifest
	if err := yaml.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse manifest: %w", err)
	}
	if m.Name == "" || m.Version == "" || m.Type == "" || m.Entry == "" {
		return nil, fmt.Errorf("manifest: name, version, type, entry are required")
	}
	if unsafeName(m.Name) || unsafeName(m.Version) {
		return nil, fmt.Errorf("manifest: name and version must not contain control characters")
	}
	if _, err := TypeDir(m.Type); err != nil {
		return nil, err
	}
	return &m, nil
}

// TypeDir maps a package type to its .rysh subdirectory.
func TypeDir(t string) (string, error) {
	switch t {
	case "agent":
		return "agents", nil
	case "loop":
		return "loops", nil
	case "recipe":
		return filepath.Join("automations", "webs"), nil
	case "humanoid":
		return "humanoids", nil
	case "mcp":
		return "mcp-packages", nil
	default:
		return "", fmt.Errorf("unknown package type %q (want agent|loop|recipe|humanoid|mcp)", t)
	}
}

// InstallName is the on-disk directory name for a (possibly namespaced) package
// name: "@rysh/code-reviewer" → "code-reviewer".
func InstallName(pkgName string) string {
	name := pkgName
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	return name
}

// Sensitive reports whether a package requests high-trust capabilities that
// warrant explicit confirmation: it wants to commit code or read secrets.
//
// The Signature field deliberately does NOT downgrade this: it is an author
// claim anyone can write, so treating it as "trusted tier" let a malicious
// manifest skip the consent gate. A verified rysh.pkg.sig does not downgrade
// it either (design 126 decision 6): every package is graded on its declared
// capabilities alone.
func (m *Manifest) Sensitive() bool {
	if m.Type == "mcp" {
		return true // it runs a command or dials a server: always asks (SKILL-STORE)
	}
	for _, t := range m.DeclaresTools {
		if t == "git_commit" {
			return true
		}
	}
	return len(m.DeclaresEnv) > 0
}

// ConsentSummary renders the declared capabilities for an install-time prompt.
func (m *Manifest) ConsentSummary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Package: %s@%s (%s)\n", m.Name, m.Version, m.Type)
	if len(m.DeclaresTools) > 0 {
		fmt.Fprintf(&b, "  tools:    %s\n", strings.Join(m.DeclaresTools, ", "))
	}
	if len(m.DeclaresChannels) > 0 {
		fmt.Fprintf(&b, "  channels: %s\n", strings.Join(m.DeclaresChannels, ", "))
	}
	if len(m.DeclaresEnv) > 0 {
		fmt.Fprintf(&b, "  env:      %s\n", strings.Join(m.DeclaresEnv, ", "))
	}
	fmt.Fprintf(&b, "  trust:    %s\n", m.trustLine())
	if m.server != nil {
		b.WriteString(m.server.consentLines(InstallName(m.Name), m.mcpUpgrade))
	}
	return b.String()
}

// LockEntry records an installed package for reproducibility.
type LockEntry struct {
	Version   string `yaml:"version"`
	Type      string `yaml:"type"`
	Checksum  string `yaml:"checksum"`
	Path      string `yaml:"path"`
	Installed string `yaml:"installed"`
	// Signer is the key id of a verified rysh.pkg.sig. Once set, a new version
	// of this name must verify for its namespace too (design 126 §4.2).
	Signer string `yaml:"signer,omitempty"`
}

// Lock is the .rysh/rysh.lock document (name → entry).
type Lock struct {
	Packages map[string]LockEntry `yaml:"packages"`
}

// LoadLock reads the lockfile from ryshDir (empty lock if absent).
func LoadLock(ryshDir string) (*Lock, error) {
	data, err := os.ReadFile(filepath.Join(ryshDir, LockFile))
	if os.IsNotExist(err) {
		return &Lock{Packages: map[string]LockEntry{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var l Lock
	if err := yaml.Unmarshal(data, &l); err != nil {
		return nil, fmt.Errorf("parse lockfile: %w", err)
	}
	if l.Packages == nil {
		l.Packages = map[string]LockEntry{}
	}
	return &l, nil
}

// Save writes the lockfile deterministically (map keys are sorted by yaml.v3).
func (l *Lock) Save(ryshDir string) error {
	if err := os.MkdirAll(ryshDir, 0o755); err != nil {
		return err
	}
	data, err := yaml.Marshal(l)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(ryshDir, LockFile), data, 0o644)
}

// InstalledNames returns the sorted set of installed package names.
func (l *Lock) InstalledNames() []string {
	out := make([]string, 0, len(l.Packages))
	for k := range l.Packages {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Sha256Hex returns "sha256:<hex>" over data.
func Sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Options controls an install.
type Options struct {
	Yes   bool // proceed past the consent prompt non-interactively
	Force bool // proceed despite sensitive/unsigned/checksum warnings (never a broken signature or a signer downgrade)
	// ExpectName, when set, is the package name the user asked for (an index
	// install); a manifest naming another package is refused.
	ExpectName string
}

// InstallFromDir installs the package rooted at srcDir into ryshDir, returning
// the manifest and any warnings.
//
// The package is first copied into a staging directory inside ryshDir,
// refusing anything that is not a regular file or a directory, and every check
// runs on that staged copy: the signature (rysh.pkg.sig, design 126), the entry
// checksum, the signer downgrade and the consent gate. Only then is the staged
// copy renamed into place, so the bytes that were checked are the bytes that
// land. A sensitive/unsigned package is refused unless Force or Yes; a broken
// signature and a signer downgrade are refused even with Force.
func InstallFromDir(srcDir, ryshDir string, opts Options) (*Manifest, []string, error) {
	if err := os.MkdirAll(ryshDir, 0o755); err != nil {
		return nil, nil, err
	}
	// Compared on resolved paths, the way copyTree walks the source: a symlink
	// to the project root must not copy .rysh into the package (security-lead
	// 15416 MED-1). A path that cannot be resolved is refused.
	inside, err := within(srcDir, ryshDir)
	if err != nil {
		return nil, nil, fmt.Errorf("install files: %w", err)
	}
	if inside {
		return nil, nil, fmt.Errorf("the rysh dir %s is inside the package directory %s; refusing to install from it", ryshDir, srcDir)
	}
	stage, err := os.MkdirTemp(ryshDir, ".pkg-stage-*")
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	if err := copyTree(srcDir, stage); err != nil {
		return nil, nil, fmt.Errorf("install files: %w", err)
	}

	manData, err := os.ReadFile(filepath.Join(stage, ManifestFile))
	if err != nil {
		return nil, nil, fmt.Errorf("read manifest: %w", err)
	}
	m, err := ParseManifest(manData)
	if err != nil {
		return nil, nil, err
	}
	if opts.ExpectName != "" && m.Name != opts.ExpectName {
		return m, nil, fmt.Errorf("asked for %s but the package manifest names %s; refusing it", opts.ExpectName, m.Name)
	}

	var warnings []string

	trust := TrustSet{}
	if _, err := os.Lstat(filepath.Join(stage, SigFile)); err == nil {
		var tw []string
		if trust, tw, err = LoadTrust(ryshDir); err != nil {
			return m, nil, err
		}
		warnings = append(warnings, tw...)
	}
	m.trust = verifyPackage(stage, m, trust)
	if m.trust.Status == SigInvalid {
		return m, warnings, fmt.Errorf("package signature verification failed for %s: %s", m.Name, m.trust.Reason)
	}

	// Verify the entry checksum when the manifest declares one.
	entryData, err := os.ReadFile(filepath.Join(stage, m.Entry))
	if err != nil {
		return m, warnings, fmt.Errorf("read entry %q: %w", m.Entry, err)
	}
	if m.Checksum != "" {
		got := Sha256Hex(entryData)
		if !strings.EqualFold(got, m.Checksum) {
			if !opts.Force {
				return m, warnings, fmt.Errorf("checksum mismatch for %s: manifest=%s got=%s (use --force to override)", m.Entry, m.Checksum, got)
			}
			warnings = append(warnings, "checksum mismatch overridden by --force")
		}
	} else {
		warnings = append(warnings, "package has no checksum")
	}

	lock, err := LoadLock(ryshDir)
	if err != nil {
		return m, warnings, err
	}
	if prev, ok := lock.Packages[m.Name]; ok && prev.Signer != "" && m.trust.Status != SigVerified {
		return m, warnings, fmt.Errorf("%s was installed signed by key %s; refusing an unsigned or untrusted-signer version (rysh uninstall %s first to change that on purpose)", m.Name, prev.Signer, m.Name)
	}

	typeDir, _ := TypeDir(m.Type)
	destRel := filepath.Join(typeDir, InstallName(m.Name))
	dest := filepath.Join(ryshDir, destRel)

	// SKILL-STORE: a type-mcp package is checked whole before consent, so a refusal writes nothing.
	var mcpStore []mcp.ServerDef
	mcpWork := ""
	if m.Type == "mcp" {
		if mcpWork, err = mcpWorkDir(ryshDir); err != nil {
			return m, warnings, err
		}
		if m.server, err = parseMCPServer(entryData, stage, dest); err != nil {
			return m, warnings, err
		}
		m.mcpUpgrade = lock.Packages[m.Name].Type == "mcp"
		if mcpStore, err = mcpStorePlan(mcpWork, m.Name, InstallName(m.Name), lock, m.server.def(InstallName(m.Name))); err != nil {
			return m, warnings, err
		}
	}

	if m.Sensitive() && !opts.Force && !opts.Yes {
		return m, warnings, &ConsentError{Manifest: m, Summary: m.ConsentSummary()}
	}

	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return m, warnings, fmt.Errorf("install files: %w", err)
	}
	// The installed version is moved aside, not removed, until the new one is
	// in place, so a failed rename puts it back (security-lead 15416 LOW-1).
	old := ""
	if _, err := os.Lstat(dest); err == nil {
		old = stage + ".old"
		if err := os.Rename(dest, old); err != nil {
			return m, warnings, fmt.Errorf("install files: %w", err)
		}
	}
	if err := os.Rename(stage, dest); err != nil {
		if old != "" {
			_ = os.Rename(old, dest)
		}
		return m, warnings, fmt.Errorf("install files: %w", err)
	}
	if m.Type == "mcp" {
		// The store entry is written only once the files are in place; a failed write puts the old version back.
		// 15824 MED-1: the approve is keyed by the launch hash, which does not cover the bytes a package-local
		// command runs, so every install or upgrade ends it first (fail closed): nothing starts before a new
		// ##mcp approve.
		err := mcp.ForgetApproval(mcpWork, InstallName(m.Name))
		if err == nil {
			err = mcp.SaveStore(mcpWork, mcpStore)
		}
		if err != nil {
			_ = os.RemoveAll(dest)
			if old != "" {
				_ = os.Rename(old, dest)
			}
			return m, warnings, fmt.Errorf("write the MCP store: %w", err)
		}
	}
	if old != "" {
		_ = os.RemoveAll(old)
	}

	signer := ""
	if m.trust.Status == SigVerified {
		signer = m.trust.KeyID
	}
	lock.Packages[m.Name] = LockEntry{
		Version:   m.Version,
		Type:      m.Type,
		Checksum:  m.Checksum,
		Path:      destRel,
		Installed: nowStamp(),
		Signer:    signer,
	}
	if err := lock.Save(ryshDir); err != nil {
		return m, warnings, fmt.Errorf("write lockfile: %w", err)
	}
	return m, warnings, nil
}

// within reports whether path is dir or below it, after resolving symlinks in
// both. Both must exist.
func within(dir, path string) (bool, error) {
	d, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false, err
	}
	p, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false, err
	}
	if d, err = filepath.Abs(d); err != nil {
		return false, err
	}
	if p, err = filepath.Abs(p); err != nil {
		return false, err
	}
	rel, err := filepath.Rel(d, p)
	if err != nil {
		return false, err
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)), nil
}

// InstallFromTarball downloads/opens a .tar.gz (URL or local path), extracts it
// to a temp dir, and installs it. The archive must contain the manifest at its
// root (or in a single top-level directory).
func InstallFromTarball(src, ryshDir string, opts Options) (*Manifest, []string, error) {
	var rc io.ReadCloser
	if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		resp, err := http.Get(src) //nolint:gosec // user-supplied registry URL
		if err != nil {
			return nil, nil, fmt.Errorf("fetch %s: %w", src, err)
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			return nil, nil, fmt.Errorf("fetch %s: status %d", src, resp.StatusCode)
		}
		rc = resp.Body
	} else {
		f, err := os.Open(src)
		if err != nil {
			return nil, nil, err
		}
		rc = f
	}
	defer func() { _ = rc.Close() }()

	tmp, err := os.MkdirTemp("", "rysh-pkg-*")
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	root, err := extractTarGz(rc, tmp)
	if err != nil {
		return nil, nil, err
	}
	return InstallFromDir(root, ryshDir, opts)
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// copyTree copies the package at src into dst, which must not exist yet or be
// empty. Only directories and regular files are copied; any other entry
// (symlink, device, fifo, socket) refuses the whole package, because following
// a symlink would copy whatever it points at into .rysh (design 126 §4.4).
func copyTree(src, dst string) error {
	root, err := filepath.EvalSymlinks(src)
	if err != nil {
		return err
	}
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if unsafeName(rel) {
			return fmt.Errorf("package path %q has a control character; refusing it", rel)
		}
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(target, 0o755)
		case !d.Type().IsRegular():
			return fmt.Errorf("package entry %q is not a regular file or directory; refusing it", filepath.ToSlash(rel))
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}

// extractTarGz extracts into destDir and returns the directory that contains
// the manifest (destDir itself, or the single top-level dir). Only directories
// and regular files are accepted; any other entry, an absolute or .. path, or
// a name with a control character refuses the archive (design 126 §4.4).
func extractTarGz(r io.Reader, destDir string) (string, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return "", fmt.Errorf("gzip: %w", err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		// Guard against path traversal and names that break the digest framing.
		clean := filepath.Clean(hdr.Name)
		if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) || unsafeName(hdr.Name) {
			return "", fmt.Errorf("unsafe path in archive: %q", hdr.Name)
		}
		target := filepath.Join(destDir, clean)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return "", err
			}
		case tar.TypeXGlobalHeader:
			// pax metadata (git archive writes one), not a file: nothing to extract.
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return "", err
			}
			f, err := os.Create(target)
			if err != nil {
				return "", err
			}
			if _, err := io.Copy(f, tr); err != nil { //nolint:gosec // bounded by archive
				_ = f.Close()
				return "", err
			}
			_ = f.Close()
		default:
			return "", fmt.Errorf("archive entry %q is not a regular file or directory (type %q); refusing the archive", hdr.Name, hdr.Typeflag)
		}
	}
	// Manifest at root?
	if _, err := os.Stat(filepath.Join(destDir, ManifestFile)); err == nil {
		return destDir, nil
	}
	// Otherwise a single top-level directory.
	entries, err := os.ReadDir(destDir)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if e.IsDir() {
			if _, err := os.Stat(filepath.Join(destDir, e.Name(), ManifestFile)); err == nil {
				return filepath.Join(destDir, e.Name()), nil
			}
		}
	}
	return "", fmt.Errorf("no %s found in archive", ManifestFile)
}

// nowStamp is overridable in tests; wall-clock RFC3339 by default.
var nowStamp = func() string { return time.Now().UTC().Format(time.RFC3339) }
