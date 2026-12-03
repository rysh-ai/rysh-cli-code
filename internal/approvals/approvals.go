// SPDX-License-Identifier: Apache-2.0

// Package approvals keeps the user's approvals of things a project file asks
// rysh to start: MCP servers (kind "mcp") and forge integrations (kind
// "integration"). MC-4 (security-lead ledger 324 note): a repository can ship
// its .rysh/ directory, so trust is never read from it. A record lives in the
// user's own state, keyed by kind, the project file's absolute path, the name,
// and a hash of everything that decides what runs or where credentials go; a
// changed definition needs a new approval.
package approvals

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
)

// File is where approvals are kept: $HOME/.rysh/approvals.json. "" (no home)
// means nothing is trusted and recording fails closed. Tests point it at a
// temp dir.
var File = func() string {
	// RYSH_APPROVALS_FILE names another file. It is the user's environment,
	// never a project file; the daemon tests point their daemons at a temp file.
	if v := strings.TrimSpace(os.Getenv("RYSH_APPROVALS_FILE")); v != "" {
		return v
	}
	// Inside a test binary, never the real home: a test must not write the
	// user's approvals. Each test process gets its own file and hands it to
	// the processes it starts (a daemon it re-runs itself as) through
	// RYSH_APPROVALS_FILE: one file shared by every test binary of the same
	// user — other packages, other checkouts — lost and bloated records.
	// testing.Testing, not the binary's name: a renamed test binary (go test
	// -o, approvals.test.exe on Windows) is still one. The file sits in a
	// 0700 directory this process creates, so nothing planted ahead of it in
	// the shared temp dir is used; none (it cannot be made) trusts nothing.
	if testing.Testing() {
		testFileOnce.Do(func() {
			dir, err := os.MkdirTemp("", "rysh-test-approvals-*")
			if err != nil {
				return
			}
			testFile = filepath.Join(dir, "approvals.json")
			_ = os.Setenv("RYSH_APPROVALS_FILE", testFile)
		})
		return testFile
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".rysh", "approvals.json")
}

var (
	testFileOnce sync.Once
	testFile     string
)

// ErrNoUserState is returned when there is no home directory to keep
// approvals in.
var ErrNoUserState = errors.New("no home directory to keep approvals in")

// mu serialises read-modify-write of the file within this process;
// lockShared does the same across processes (the daemon and a CLI, or
// parallel test binaries sharing the test default file).
var mu sync.Mutex

// lockShared takes the cross-process lock for a read-modify-write of the
// approvals file and returns its release. Readers (Check) take no lock: save
// replaces the file by rename, so a read sees the old or the new file whole.
func lockShared() (func(), error) {
	path := File()
	if path == "" {
		return nil, ErrNoUserState
	}
	if err := privfile.MkdirAllOwnerOnly(filepath.Dir(path)); err != nil {
		return nil, err
	}
	return lockFile(path)
}

type record struct {
	Kind       string `json:"kind"`
	Store      string `json:"store"` // absolute path of the project file
	Name       string `json:"name"`
	Hash       string `json:"hash"`
	ApprovedAt string `json:"approved_at"`
}

// Hash is the hex sha256 of v's JSON encoding followed by extra (for example
// a spec file's bytes).
func Hash(v any, extra ...[]byte) string {
	h := sha256.New()
	b, _ := json.Marshal(v)
	h.Write(b)
	for _, e := range extra {
		h.Write([]byte{0})
		h.Write(e)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// StoreKey is path made absolute, with the symlinks of its nearest existing
// ancestor resolved, so one project file has one key however it is reached
// and whether or not its directory exists yet.
func StoreKey(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	dir, rest := abs, ""
	for {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(real, rest), nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return abs, nil
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = parent
	}
}

func load() ([]record, error) {
	path := File()
	if path == "" {
		return nil, ErrNoUserState
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(data)) == "" {
		return nil, nil
	}
	var recs []record
	if err := json.Unmarshal(data, &recs); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return recs, nil
}

func save(recs []record) error {
	path := File()
	if path == "" {
		return ErrNoUserState
	}
	dir := filepath.Dir(path)
	if err := privfile.MkdirAllOwnerOnly(dir); err != nil {
		return err
	}
	if recs == nil {
		recs = []record{}
	}
	data, err := json.MarshalIndent(recs, "", "  ")
	if err != nil {
		return err
	}
	return privfile.WriteFile(path, append(data, '\n'))
}

// Check reports whether kind/name in the project file store is approved with
// exactly hash, and if not, why (naming approveHint, the command that
// approves it).
func Check(kind, store, name, hash, approveHint string) (bool, string) {
	key, err := StoreKey(store)
	if err != nil {
		return false, "the project path could not be resolved; " + approveHint
	}
	if fileInsideWorkspace(key) {
		return false, "the approvals file is inside this workspace, where the repository could ship it; set RYSH_APPROVALS_FILE outside it, then: " + approveHint
	}
	mu.Lock()
	recs, err := load()
	mu.Unlock()
	if err != nil {
		return false, "approvals could not be read (" + err.Error() + "); " + approveHint
	}
	changed := false
	for _, r := range recs {
		if r.Kind == kind && r.Store == key && r.Name == name {
			if r.Hash == hash {
				return true, ""
			}
			changed = true
		}
	}
	if changed {
		return false, "its definition changed since it was approved; review it and run: " + approveHint
	}
	return false, "not approved on this machine (approvals are kept in ~/.rysh, never in the project); review it and run: " + approveHint
}

// Record stores the user's approval of kind/name in store with hash,
// replacing any earlier one.
func Record(kind, store, name, hash string) error {
	key, err := StoreKey(store)
	if err != nil {
		return err
	}
	if fileInsideWorkspace(key) {
		return errors.New("the approvals file is inside this workspace; set RYSH_APPROVALS_FILE outside it")
	}
	mu.Lock()
	defer mu.Unlock()
	unlock, err := lockShared()
	if err != nil {
		return err
	}
	defer unlock()
	recs, err := load()
	if err != nil {
		return err
	}
	out := recs[:0]
	for _, r := range recs {
		if r.Kind != kind || r.Store != key || r.Name != name {
			out = append(out, r)
		}
	}
	out = append(out, record{Kind: kind, Store: key, Name: name, Hash: hash, ApprovedAt: time.Now().UTC().Format(time.RFC3339)})
	return save(out)
}

// Forget drops the approval of kind/name in store.
func Forget(kind, store, name string) error {
	key, err := StoreKey(store)
	if err != nil {
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	unlock, err := lockShared()
	if err != nil {
		return err
	}
	defer unlock()
	recs, err := load()
	if err != nil || len(recs) == 0 {
		return err
	}
	out := recs[:0]
	for _, r := range recs {
		if r.Kind != kind || r.Store != key || r.Name != name {
			out = append(out, r)
		}
	}
	return save(out)
}

// fileInsideWorkspace reports whether the approvals file lies inside the
// workspace a store key belongs to — the directory holding its .rysh — where a
// repository could ship it (WT-5).
func fileInsideWorkspace(storeKey string) bool {
	f := File()
	if f == "" {
		return false
	}
	file, err := StoreKey(f)
	if err != nil {
		return true
	}
	dir := storeKey
	for {
		if filepath.Base(dir) == ".rysh" {
			root := filepath.Dir(dir)
			// WT-5a: rysh started from the home directory has ~/.rysh as its
			// workspace .rysh: that is the user's own state, not a repository.
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				if h, err := StoreKey(home); err == nil && h == root {
					return false
				}
			}
			rel, err := filepath.Rel(root, file)
			return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
}
