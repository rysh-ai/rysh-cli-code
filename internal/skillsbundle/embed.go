// SPDX-License-Identifier: Apache-2.0

// Package skillsbundle embeds the rysh-ai/rysh-skills skills the client ships
// (row SK, rr-order-206): rysh-skills.tar is `git archive --format=tar <PIN>`
// of the skills/ tree without its test and harness scripts (SK-2), and PIN is
// that commit. Re-cut both only with
// scripts/check-skills-bundle.sh --write, after security-lead's read of the
// new pin (ledger 388 SKL-1); the release runs the same script to check them.
//
// One tar rather than a tree, because the OSS export deletes every *.md outside
// its keep-list: a tar under internal/ ships in the OSS client unchanged.
package skillsbundle

import (
	_ "embed"
	"strings"
)

//go:embed PIN
var pin string

//go:embed rysh-skills.tar
var tarball []byte

// Pin is the pinned rysh-skills commit (40 hex).
func Pin() string { return strings.TrimSpace(pin) }

// Tar is the embedded skills tarball.
func Tar() []byte { return tarball }
