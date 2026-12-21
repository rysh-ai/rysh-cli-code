// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// InstallResult is what an install did, for the CLI to print and the web API
// to return.
type InstallResult struct {
	Name      string   `json:"name"`
	Version   string   `json:"version"`
	Type      string   `json:"type"`
	Path      string   `json:"path"` // relative to the rysh dir
	Warnings  []string `json:"warnings,omitempty"`
	Consent   string   `json:"consent"` // from the verified archive's manifest
	Sensitive bool     `json:"sensitive"`
	Signer    string   `json:"signer,omitempty"` // key id of a verified rysh.pkg.sig (design 126)
}

// ConsentError is a sensitive package refused because nobody consented. It
// carries the manifest from inside the verified archive, so a caller can show
// what the package wants and ask before installing with Yes.
type ConsentError struct {
	Manifest *Manifest
	Summary  string
}

func (e *ConsentError) Error() string {
	return "package requests sensitive capabilities (git_commit and/or env secrets); re-run with --yes to accept or --force"
}

// IndexURL resolves the index location: RYSH_REGISTRY_URL beats config, config
// beats the first-party default. The env override is what makes an air-gapped
// or company-internal registry a one-liner rather than a config edit.
func IndexURL(configURL string) string {
	if v := strings.TrimSpace(os.Getenv("RYSH_REGISTRY_URL")); v != "" {
		return v
	}
	if v := strings.TrimSpace(configURL); v != "" {
		return v
	}
	return DefaultIndexURL
}

// InstallSpec resolves `@ns/name[@version]` through the index and installs the
// artifact it points at, after its index checksum verifies.
//
// The consent summary comes from the manifest INSIDE the verified archive, not
// from the index: the index says where the bytes are, the package says what it
// wants. Trusting the index for the latter would let a compromised catalogue
// under-declare a package's tools and env access.
func InstallSpec(indexURL, spec, ryshDir string, opts Options) (*InstallResult, error) {
	idx, err := FetchIndex(indexURL, 0)
	if err != nil {
		return nil, err
	}
	name, _, art, err := idx.Resolve(spec)
	if err != nil {
		return nil, err
	}
	opts.ExpectName = name
	m, warnings, err := InstallFromIndex(AbsoluteURL(indexURL, art.URL), art.Checksum, ryshDir, opts)
	if err != nil {
		return nil, err
	}
	td, _ := TypeDir(m.Type)
	return &InstallResult{
		Name: m.Name, Version: m.Version, Type: m.Type,
		Path:     filepath.Join(td, InstallName(m.Name)),
		Warnings: warnings, Consent: m.ConsentSummary(), Sensitive: m.Sensitive(),
		Signer: m.Signer(),
	}, nil
}

// Uninstall removes an installed package: its folder and its lock entry. It
// acts only on a name in the lock, and only on a lock path that is exactly
// <type folder>/<name>, so a forged lock entry cannot delete anything else.
func Uninstall(ryshDir, name string) error {
	lock, err := LoadLock(ryshDir)
	if err != nil {
		return err
	}
	e, ok := lock.Packages[name]
	if !ok {
		return fmt.Errorf("%s is not installed", name)
	}
	td, err := TypeDir(e.Type)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	want := filepath.Join(td, InstallName(name))
	if filepath.IsAbs(e.Path) || filepath.Clean(e.Path) != want {
		return fmt.Errorf("%s: the lockfile path %q is not %s; refusing to delete it", name, e.Path, want)
	}
	if e.Type == "mcp" {
		// Its own server entry and approval go first, so no store entry points at removed files.
		if err := uninstallMCP(ryshDir, name); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	if err := os.RemoveAll(filepath.Join(ryshDir, want)); err != nil {
		return fmt.Errorf("remove %s: %w", want, err)
	}
	delete(lock.Packages, name)
	return lock.Save(ryshDir)
}
