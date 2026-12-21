// SPDX-License-Identifier: Apache-2.0

//go:build !darwin && !windows

package approvals

import "errors"

// cloneFile is APFS only; elsewhere the caller copies.
func cloneFile(src, dst string) error { return errors.New("no clonefile") }
