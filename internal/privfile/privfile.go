// SPDX-License-Identifier: Apache-2.0

// Package privfile writes and checks files that only their owner may read:
// tokens, keys, secrets, private state (WIN-P P8/P8b, security-lead ledger 479).
//
// Unix: files are 0600, directories 0700, and Check refuses group/other bits,
// a symlink, or another user's file.
//
// Windows has no mode bits (every file reads 0666), so the owner-only rule is
// the DACL. WriteFile creates its temp file with a protected DACL that holds
// one ACE (the process token's user, full control) set AT CREATE through
// SECURITY_ATTRIBUTES, so there is no window where the bytes sit under an
// inherited ACL (P8-1). Check fails closed (P8-3): an unreadable descriptor, a
// NULL DACL, or any effective ALLOW ACE for a SID other than the token user,
// SYSTEM or Administrators is refused. A file under the default profile ACL
// (user + SYSTEM + Administrators) passes.
package privfile

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// WriteFile replaces path with data, owner-only: a temp file in the same
// directory (private from creation), written, synced, then renamed over path.
func WriteFile(path string, data []byte) error {
	dir, base := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	tmp, err := createPrivateTemp(dir, "."+base+".tmp-")
	if err != nil {
		return fmt.Errorf("privfile: %w", err)
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			tmp.Close()
			os.Remove(name)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("privfile: write %s: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("privfile: sync %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("privfile: close %s: %w", path, err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("privfile: rename %s: %w", path, err)
	}
	ok = true
	return nil
}

// tempName is the name a private temp file gets from pattern and its random
// part (the Windows maker builds names itself; unix uses os.CreateTemp). It
// keeps os.CreateTemp's rule: the last '*' is replaced by the random part,
// else the random part is appended (15262 R1: a '*' left in the name is
// refused by CreateFile).
func tempName(pattern, random string) string {
	if i := strings.LastIndexByte(pattern, '*'); i >= 0 {
		return pattern[:i] + random + pattern[i+1:]
	}
	return pattern + random
}

// CreateTemp is os.CreateTemp whose file is owner-only from creation on
// every OS (0600 on unix, an owner-only DACL on Windows), for a caller that
// must place the file itself (a hard link, say) rather than rename it.
func CreateTemp(dir, pattern string) (*os.File, error) {
	return createPrivateTemp(dir, pattern)
}

// MkdirAll makes path and any missing parents; the directories it creates
// are owner-only (P8-4). An existing path must already pass Check.
func MkdirAll(path string) error {
	if fi, err := os.Lstat(path); err == nil {
		if !fi.IsDir() {
			return fmt.Errorf("privfile: %s is not a directory", path)
		}
		return Check(path)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("privfile: %w", err)
	}
	if parent := filepath.Dir(path); parent != path {
		if _, err := os.Lstat(parent); os.IsNotExist(err) {
			if err := MkdirAll(parent); err != nil {
				return err
			}
		}
	}
	if err := mkdirPrivate(path); err != nil && !os.IsExist(err) {
		return fmt.Errorf("privfile: mkdir %s: %w", path, err)
	}
	return Check(path)
}

// Check returns nil only when path (a regular file or a directory, not a
// symlink) can be read by its owner alone.
func Check(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("privfile: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("privfile: %s is a symlink", path)
	}
	if !fi.Mode().IsRegular() && !fi.IsDir() {
		return fmt.Errorf("privfile: %s is not a regular file or directory", path)
	}
	return checkOwnerOnly(path, fi)
}

// MkdirAllOwnerOnly is os.MkdirAll(path, 0o700) whose newly created
// directories are owner-only on every OS (P8-4). Existing directories are
// left as they are, as os.MkdirAll leaves them; use TightenDir for a
// directory that must be owner-only even when it already exists.
func MkdirAllOwnerOnly(path string) error {
	var missing []string
	for p := filepath.Clean(path); ; {
		fi, err := os.Stat(p)
		if err == nil {
			if !fi.IsDir() {
				return fmt.Errorf("privfile: %s is not a directory", p)
			}
			break
		}
		if !os.IsNotExist(err) {
			return fmt.Errorf("privfile: %w", err)
		}
		missing = append(missing, p)
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		p = parent
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := mkdirPrivate(missing[i]); err != nil && !os.IsExist(err) {
			return fmt.Errorf("privfile: mkdir %s: %w", missing[i], err)
		}
	}
	return nil
}

// TightenDir makes an existing directory owner-only: chmod 0700 on Unix, a
// protected owner-only DACL (inherited by new children) on Windows.
func TightenDir(path string) error {
	if err := tightenDir(path); err != nil {
		return fmt.Errorf("privfile: tighten %s: %w", path, err)
	}
	return nil
}
