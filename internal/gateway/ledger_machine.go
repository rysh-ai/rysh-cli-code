// SPDX-License-Identifier: Apache-2.0

package gateway

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"

	sharedmsg "github.com/rysh-ai/rysh-cli-shared/msg"

	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
)

// ---- T3-6: which machine a history batch comes from, and its limits ------
//
// Day totals are absolute and the server replaces a member's row with each
// upload, so without a machine in the key a member's second machine would
// overwrite the first one's day. The machine key is an HMAC of a random
// secret kept on this machine (never derived from the hardware or the host
// name) with the workspace id: stable for this machine in one workspace,
// unrelated across workspaces, and saying nothing about the machine.

// machineSecretFile holds the secret, 64 hex, mode 0600, in the user's rysh
// home directory.
const machineSecretFile = "machine-secret"

// SetLimitsSource installs what gives the newest limit readings; it is
// called right after the history source, so both come from one scan. Call
// before Start.
func (c *LedgerClient) SetLimitsSource(fn func() []sharedmsg.GatewayLimitReading) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.limitsSource = fn
	c.mu.Unlock()
}

// SetMachineKey sets the key a history batch names (MachineKey). Call before
// Start; an invalid key is no key.
func (c *LedgerClient) SetMachineKey(k string) {
	if c == nil {
		return
	}
	if !sharedmsg.MachineKeyValid(k) {
		k = ""
	}
	c.mu.Lock()
	c.machineKey = k
	c.mu.Unlock()
}

// MachineKey is this machine's key in workspace: HMAC-SHA256 of the secret
// in dir (made on first use) with the workspace id, as 32 hex. A secret that
// is not a regular file (a symlink, say) is an error, never followed.
func MachineKey(dir, workspace string) (string, error) {
	secret, err := machineSecret(filepath.Join(dir, machineSecretFile))
	if err != nil {
		return "", err
	}
	m := hmac.New(sha256.New, secret)
	_, _ = io.WriteString(m, "rysh usage machine key v1\x00"+workspace)
	return hex.EncodeToString(m.Sum(nil))[:32], nil
}

// writeSecret writes the new secret's hex into its temp file (a test seam).
var writeSecret = func(f *os.File, s string) error {
	_, err := io.WriteString(f, s)
	return err
}

func machineSecret(path string) ([]byte, error) {
	if fi, err := os.Lstat(path); err == nil {
		if !fi.Mode().IsRegular() {
			return nil, errors.New("gateway: machine secret is not a regular file")
		}
		if runtime.GOOS == "windows" {
			// MS-1 on Windows: no mode bits there (every file reads 0666, so
			// the mode test refused every existing secret and the key was ""
			// from the second start on: G10 Windows run). The owner-only
			// rule is the DACL, which privfile.Check reads (WIN-P).
			if err := privfile.Check(path); err != nil {
				return nil, fmt.Errorf("gateway: machine secret is readable by others: %w", err)
			}
		} else if fi.Mode().Perm()&0o077 != 0 {
			// MS-1: a secret others can read is not a secret.
			return nil, errors.New("gateway: machine secret is readable by others (want mode 0600)")
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		s, err := hex.DecodeString(string(b))
		if err != nil || len(s) != 32 {
			return nil, errors.New("gateway: machine secret unreadable")
		}
		return s, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	s := make([]byte, 32)
	if _, err := rand.Read(s); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	// Whole or nothing (cli-core T3-6 review): write a 0600 temp file in the
	// same directory, then hard-link it to path. Link fails when path exists,
	// so two daemons still agree on one secret, and nobody ever reads a short
	// file left by a crash or a half-done write.
	// privfile: 0600 on unix as before, and owner-only by DACL on Windows,
	// where the check above reads the DACL (an inherited one can fail it).
	f, err := privfile.CreateTemp(filepath.Dir(path), "."+machineSecretFile+"-*")
	if err != nil {
		return nil, err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := writeSecret(f, hex.EncodeToString(s)); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("gateway: writing the machine secret: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	if err := os.Link(tmp, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return machineSecret(path) // another daemon made it first
		}
		return nil, err
	}
	return s, nil
}
