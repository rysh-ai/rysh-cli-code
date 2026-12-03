// SPDX-License-Identifier: Apache-2.0

//go:build windows

package agentenv

import (
	"errors"
	"os"
)

// keepAcrossExec: exec-clean does not exec on Windows, so no lease passes.
func keepAcrossExec(*os.File) error { return errors.New("not supported on Windows") }
