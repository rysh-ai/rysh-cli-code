// SPDX-License-Identifier: Apache-2.0

package review

import "testing"

// A Windows path remote (C:\srv\git\acme\widgets.git, or C:/...) is a local
// path, as git reads it there, never an scp-like host "C" (G10: every
// approve test failed "is not on 127.0.0.1" on Windows).
func TestPRTargetReadsADriveLetterPathAsLocal(t *testing.T) {
	clearTokens(t)
	for _, p := range []string{`C:\srv\git\acme\widgets.git`, `C:/srv/git/acme/widgets.git`, `d:\acme\widgets`} {
		if o, r, err := PRTarget(p, "http://127.0.0.1:9"); err != nil || o != "acme" || r != "widgets" {
			t.Errorf("%s with a loopback API: %s/%s %v", p, o, r, err)
		}
		for _, api := range []string{"https://ghe.example.invalid/api/v3", "https://api.github.com"} {
			if _, _, err := PRTarget(p, api); err == nil {
				t.Errorf("%s accepted for %s: a local path", p, api)
			}
		}
	}
	// scp-like stays scp-like.
	if o, r, err := PRTarget("git@ghe.example.invalid:acme/widgets.git", "https://ghe.example.invalid/api/v3"); err != nil || o != "acme" || r != "widgets" {
		t.Errorf("scp-like: %s/%s %v", o, r, err)
	}
}
