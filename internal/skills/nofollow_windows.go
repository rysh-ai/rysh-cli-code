// SPDX-License-Identifier: Apache-2.0

//go:build windows

package skills

// oNoFollow does not exist on windows; the write paths never reach an open
// there, because writesSupported is false.
const oNoFollow = 0

// writesSupported is false on windows: without a no-follow open every write
// path refuses, fail closed (a reparse-point-aware form is a later row with
// its own security read).
var writesSupported = false
