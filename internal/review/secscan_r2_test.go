// SPDX-License-Identifier: Apache-2.0

package review

import "testing"

// GitHub leaves out the patch of a file whose diff is too large. A manifest
// or a file that runs as commands with no patch cannot be read, so it is a
// finding of its class (on no line), never a silent pass.
func TestScanPRFailsClosedOnAnOmittedPatch(t *testing.T) {
	s := ScanPR([]PRFile{
		{Path: "web/package-lock.json", Status: "modified"},
		{Path: "deploy/run.sh", Status: "added"},
		{Path: "docs/logo.png", Status: "modified"},
		{Path: "old/gone.sh", Status: "removed"},
	}, nil)
	got := map[string]SecFinding{}
	for _, f := range s.Findings {
		got[f.Path] = f
	}
	if f, ok := got["web/package-lock.json"]; !ok || f.Class != SecDependency || f.Line != 0 || f.Rule != "diff-not-given" {
		t.Errorf("lock file with no patch: %+v, want a dependency finding on no line by diff-not-given", f)
	}
	if f, ok := got["deploy/run.sh"]; !ok || f.Class != SecRiskyCommand || f.Line != 0 || f.Rule != "diff-not-given" {
		t.Errorf("script with no patch: %+v, want a risky_command finding on no line by diff-not-given", f)
	}
	if len(s.Findings) != 2 {
		t.Errorf("findings %+v, want only those two (an image and a removed script are not findings)", s.Findings)
	}
	if cs := SecurityComments(s); len(cs) != 0 {
		t.Errorf("findings on no line became line comments: %+v", cs)
	}
}
