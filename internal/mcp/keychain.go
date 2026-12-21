// SPDX-License-Identifier: Apache-2.0

package mcp

// The OS keychain token store for MCP OAuth (MCP-OAUTH-B). macOS uses the
// login keychain through /usr/bin/security, Linux the Secret Service through
// /usr/bin/secret-tool. A token never goes on a command line: `security -i`
// and `secret-tool store` read it on stdin, so ps never shows it. The tools
// are named by absolute path, never looked up on PATH. The item's account is
// a hash of the server URL, so the keychain list shows no URL.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// keychainService is the item's service name in the keychain.
const keychainService = "rysh-mcp-oauth"

const (
	securityTool   = "/usr/bin/security"
	secretToolPath = "/usr/bin/secret-tool"
	// securityNotFound is security's exit status for "no such item".
	securityNotFound = 44
	keychainTimeout  = 30 * time.Second
)

// keychainRunner runs one tool with stdin and returns its stdout.
type keychainRunner func(path string, args []string, stdin []byte) ([]byte, error)

// keychainExitError is a tool that ran and exited non-zero.
type keychainExitError struct{ code int }

func (e *keychainExitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }

// runKeychainTool runs path with stdin; stderr is dropped (it is never shown,
// so nothing the tool says about an item reaches a log).
func runKeychainTool(path string, args []string, stdin []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), keychainTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Stdin = bytes.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = io.Discard
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return out.Bytes(), &keychainExitError{code: ee.ExitCode()}
	}
	return out.Bytes(), err
}

// keychainStore is a TokenStore over the OS keychain.
type keychainStore struct {
	goos string
	run  keychainRunner
}

func newKeychainStore() keychainStore {
	return keychainStore{goos: runtime.GOOS, run: runKeychainTool}
}

// keychainAccount is the item's account name for key: a hash, so the keychain
// list shows no server URL.
func keychainAccount(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "mcp-" + hex.EncodeToString(sum[:16])
}

func (k keychainStore) supported() error {
	if k.run == nil || (k.goos != "darwin" && k.goos != "linux") {
		return fmt.Errorf("mcp oauth: no OS keychain on %s: the sign-in is not kept", k.goos)
	}
	return nil
}

func exitCode(err error) int {
	var ke *keychainExitError
	if errors.As(err, &ke) {
		return ke.code
	}
	return -1
}

func (k keychainStore) Load(key string) (Token, bool, error) {
	if err := k.supported(); err != nil {
		return Token{}, false, err
	}
	acct := keychainAccount(key)
	var out []byte
	var err error
	switch k.goos {
	case "darwin":
		out, err = k.run(securityTool, []string{"find-generic-password", "-a", acct, "-s", keychainService, "-w"}, nil)
		if exitCode(err) == securityNotFound {
			return Token{}, false, nil
		}
	default:
		out, err = k.run(secretToolPath, []string{"lookup", "service", keychainService, "account", acct}, nil)
		if err != nil && len(bytes.TrimSpace(out)) == 0 && exitCode(err) == 1 {
			return Token{}, false, nil // secret-tool: no such item
		}
	}
	if err != nil {
		return Token{}, false, fmt.Errorf("mcp oauth: read the keychain: %w", err)
	}
	payload := strings.TrimSpace(string(out))
	if payload == "" {
		return Token{}, false, nil
	}
	raw, err := hex.DecodeString(payload)
	if err != nil {
		return Token{}, false, errors.New("mcp oauth: the keychain item is not a rysh token")
	}
	var t Token
	if err := json.Unmarshal(raw, &t); err != nil {
		return Token{}, false, errors.New("mcp oauth: the keychain item is not a rysh token")
	}
	return t, true, nil
}

// Save writes the token (as hex JSON, so no quoting can break the stdin
// line), then reads it back: `security -i` does not fail on a bad line.
func (k keychainStore) Save(key string, t Token) error {
	if err := k.supported(); err != nil {
		return err
	}
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	payload := hex.EncodeToString(raw)
	acct := keychainAccount(key)
	switch k.goos {
	case "darwin":
		line := "add-generic-password -U -a " + acct + " -s " + keychainService + " -w " + payload + "\n"
		_, err = k.run(securityTool, []string{"-i"}, []byte(line))
	default:
		_, err = k.run(secretToolPath, []string{"store", "--label=rysh MCP sign-in", "service", keychainService, "account", acct}, []byte(payload))
	}
	if err != nil {
		return fmt.Errorf("mcp oauth: write the keychain: %w", err)
	}
	got, ok, err := k.Load(key)
	if err != nil {
		return err
	}
	if !ok || got.Access != t.Access {
		return errors.New("mcp oauth: the keychain did not keep the token")
	}
	return nil
}

func (k keychainStore) Delete(key string) error {
	if err := k.supported(); err != nil {
		return err
	}
	acct := keychainAccount(key)
	var err error
	switch k.goos {
	case "darwin":
		_, err = k.run(securityTool, []string{"delete-generic-password", "-a", acct, "-s", keychainService}, nil)
		if exitCode(err) == securityNotFound {
			return nil
		}
	default:
		_, err = k.run(secretToolPath, []string{"clear", "service", keychainService, "account", acct}, nil)
	}
	if err != nil {
		return fmt.Errorf("mcp oauth: delete the keychain item: %w", err)
	}
	return nil
}
