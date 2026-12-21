// SPDX-License-Identifier: Apache-2.0

package approvals

import (
	"os"
	"sync"
	"testing"
	"time"
)

// keptDir holds files a test execs that must outlive the test (E-113): a
// new executable is scanned by macOS when it runs, and removing it while
// syspolicyd still scans it crashes syspolicyd. It is removed once, after
// the whole package has run, and a pause after the last test.
var (
	keptOnce sync.Once
	keptDir  string
)

// keptPause is how long the files stay after the last test.
const keptPause = 3 * time.Second

// keptFixtureDir returns a fresh directory under keptDir, not removed at the
// end of the test.
func keptFixtureDir(t *testing.T) string {
	t.Helper()
	keptOnce.Do(func() {
		d, err := os.MkdirTemp("", "approvals-kept-fixtures-")
		if err != nil {
			t.Fatalf("kept fixtures: %v", err)
		}
		keptDir = d
	})
	d, err := os.MkdirTemp(keptDir, "fixture-")
	if err != nil {
		t.Fatalf("kept fixture dir: %v", err)
	}
	return d
}

func TestMain(m *testing.M) {
	code := m.Run()
	if keptDir != "" {
		time.Sleep(keptPause)
		_ = os.RemoveAll(keptDir)
	}
	os.Exit(code)
}
