// SPDX-License-Identifier: Apache-2.0

package memory

import (
	"fmt"
	"path/filepath"
	"regexp"
	"time"
)

// RolesDir holds one store per role agent (G15a): <RyshDir>/memory/roles/<role>.
const RolesDir = "roles"

var rolePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)

// OpenRole returns the store of one role agent. Roles do not share entries
// with each other or with the workspace store.
// ValidRoleName reports whether role may name a role store (and a crew).
func ValidRoleName(role string) bool { return rolePattern.MatchString(role) }

func OpenRole(ryshDir, role string) (*Store, error) {
	if !rolePattern.MatchString(role) {
		return nil, fmt.Errorf("role %q: want lower-case letters, digits, - or _ (at most 40)", role)
	}
	root := filepath.Join(ryshDir, DirName, RolesDir, role)
	return &Store{root: root, dir: filepath.Join(root, EntriesDir), now: time.Now}, nil
}
