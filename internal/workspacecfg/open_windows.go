// SPDX-License-Identifier: Apache-2.0

//go:build windows

package workspacecfg

import (
	"errors"
	"os"
)

// errNoNoFollow: Windows has no O_NOFOLLOW, so the env copy is refused there (security-lead ledger 435 E2-4).
var errNoNoFollow = errors.New("the env copy is not available on Windows (no O_NOFOLLOW)")

func openNoFollow(*os.Root, string) (*os.File, error) { return nil, errNoNoFollow }

func createExcl(*os.Root, string) (*os.File, error) { return nil, errNoNoFollow }
