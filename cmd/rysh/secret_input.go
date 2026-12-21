// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ASSIST-PASTE: a terminal can wrap a paste in bracketed-paste markers, and a
// copy can carry other bytes no one sees; a key holding them fails later as
// "invalid header field value", which reads like a network error.

// errSecretHiddenChars names the problem, never the value.
var errSecretHiddenChars = errors.New("the pasted value has hidden characters; paste it again (or type it)")

// cleanSecretInput trims a typed or pasted secret, drops bracketed-paste
// markers, and refuses invalid UTF-8 or any control, DEL, invisible format or
// non-plain space character left inside. A plain space stays: the same prompt
// reads e-mail app passwords and one-line JSON credentials (S-1).
func cleanSecretInput(raw string) (string, error) {
	s := strings.ReplaceAll(raw, "\x1b[200~", "")
	s = strings.ReplaceAll(s, "\x1b[201~", "")
	s = strings.TrimSpace(s)
	if !utf8.ValidString(s) {
		return "", errSecretHiddenChars
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || (unicode.IsSpace(r) && r != ' ') {
			return "", errSecretHiddenChars
		}
	}
	return s, nil
}
