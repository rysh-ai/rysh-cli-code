// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package main

// fileBusy: unix has no share locks on open, so no read is ever "busy".
func fileBusy(error) bool { return false }
