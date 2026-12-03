// SPDX-License-Identifier: Apache-2.0

package agentenv

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/rysh-ai/rysh-cli-code/internal/policy"
	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
)

// SC-E8 (design out/surpass-e8-design.md; security-lead GO ledger 441): the
// workspace policy's managed.env. env.set is an ALLOW-list (E8-1): proxies,
// locale, time zone and the org's ORG_ prefix, never a credential-shaped
// name, so a pushed policy cannot reach code execution (PATH, LD_*,
// NODE_OPTIONS, BASH_ENV, ...) or redirect governed traffic (*_BASE_URL).
// It is applied AFTER the credential filter; env.deny adds names to the drop
// list on every path.

// ManagedEnvFile is where the daemon writes the managed env for exec-clean
// (the interactive agent panes run it as their own process), under .rysh/.
const ManagedEnvFile = "managed-env.json"

// ManagedSetAllowed reports whether managed.env.set may set name: the
// policy's allow-list (policy.ManagedEnvAllowed, also checked when the policy
// is parsed) and not a name the credential filter drops.
func ManagedSetAllowed(name string) bool {
	return policy.ManagedEnvAllowed(name) && !Denied(name)
}

// Managed is the managed env in force: names to set and names to drop.
// File is where it is written for exec-clean ("" when not written).
type Managed struct {
	Set  map[string]string `json:"set,omitempty"`
	Deny []string          `json:"deny,omitempty"`
	File string            `json:"-"`
	// SHA256 is the hex sha256 of File as the daemon wrote it: exec-clean
	// refuses a file that does not match (E8-4, ledger 441: .rysh/ is
	// agent-writable).
	SHA256 string `json:"-"`
}

var managed atomic.Pointer[Managed]

// SetManaged makes m the daemon's managed env (the zero value clears it).
func SetManaged(m Managed) {
	if len(m.Set) == 0 && len(m.Deny) == 0 {
		managed.Store(nil)
		return
	}
	managed.Store(&m)
}

func currentManaged() Managed {
	if p := managed.Load(); p != nil {
		return *p
	}
	return Managed{}
}

// managedDenied reports whether m drops name.
func (m Managed) denied(name string) bool {
	for _, n := range m.Deny {
		if n == name {
			return true
		}
	}
	return false
}

// apply drops m's deny names from env, then sets each allowed name of m.Set
// (replacing any value env had), in name order. A name off the allow-list is
// skipped here too, whatever wrote m.
func (m Managed) apply(env []string) []string {
	if len(m.Set) == 0 && len(m.Deny) == 0 {
		return env
	}
	set := map[string]bool{}
	for n := range m.Set {
		if ManagedSetAllowed(n) {
			set[n] = true
		}
	}
	out := make([]string, 0, len(env)+len(set))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if m.denied(name) || set[name] {
			continue
		}
		out = append(out, kv)
	}
	names := make([]string, 0, len(set))
	for n := range set {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		out = append(out, n+"="+m.Set[n])
	}
	return out
}

// WriteManagedFile writes m for exec-clean, 0600, replaced atomically.
func WriteManagedFile(path string, m Managed) error {
	_, err := WriteManagedFileSum(path, m)
	return err
}

// WriteManagedFileSum is WriteManagedFile, returning the sha256 of the bytes
// written: the daemon passes it to exec-clean next to the file.
func WriteManagedFileSum(path string, m Managed) (string, error) {
	data, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), writeManagedBytes(path, data)
}

func writeManagedBytes(path string, data []byte) error {
	return privfile.WriteFile(path, data)
}

// readManagedFile reads what WriteManagedFile wrote, only if its bytes have
// the sha256 the daemon gave.
func readManagedFile(path, wantSHA256 string) (Managed, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Managed{}, err
	}
	sum := sha256.Sum256(data)
	if wantSHA256 == "" || hex.EncodeToString(sum[:]) != strings.ToLower(wantSHA256) {
		return Managed{}, errors.New("not the file the daemon wrote")
	}
	var m Managed
	if err := json.Unmarshal(data, &m); err != nil {
		return Managed{}, errors.New("unreadable")
	}
	return m, nil
}
