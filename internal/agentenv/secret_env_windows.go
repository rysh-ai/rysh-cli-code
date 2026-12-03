// SPDX-License-Identifier: Apache-2.0

//go:build windows

package agentenv

import (
	"errors"
	"os"
)

// SecretEnvSupported refuses --secret-env on Windows: the one-shot file's
// checks (owner, no group or other mode bits) have no Windows meaning, so it
// fails closed rather than hand over a key unchecked.
func SecretEnvSupported() error {
	return errors.New("--secret-env is not supported on Windows")
}

// ownedByMe is never true here: SecretEnvSupported refuses first.
func ownedByMe(os.FileInfo) bool { return false }
