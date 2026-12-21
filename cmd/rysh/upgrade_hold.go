// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/session"
)

// UPG-HOLD (sprint 0.2.26): a heavy slot-run adds "<owner> <slot-run pid>
// <label>" to <rysh dir>/upgrade-hold for as long as it runs, and a daemon
// upgrade on attach waits while any of those runs is alive, so a pane restart
// never cuts a heavy run (12-02). --upgrade --force skips the hold.

// holdLine is the strict line form; anything else is ignored (security-lead
// 1689 UH-1). Owner and label are slot-run's own --as and --label shapes
// (security-lead 15629), so a label never holds a space or a control byte.
var holdLine = regexp.MustCompile(`^([a-z][a-z0-9-]{0,40}) ([0-9]+) ([A-Za-z0-9._:-]{1,60})$`)

// upgradeHolds lists the lines of <ryshDir>/upgrade-hold whose pid is a live
// slot-run. A missing file, a dead pid, or a live pid that is not slot-run
// holds nothing: a line left behind whose pid was reused must not hold
// upgrades for good (UH-1).
func upgradeHolds(ryshDir string) []string {
	if ryshDir == "" {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(ryshDir, "upgrade-hold"))
	if err != nil {
		return nil
	}
	var live []string
	for _, ln := range strings.Split(string(b), "\n") {
		m := holdLine.FindStringSubmatch(ln)
		if m == nil {
			continue
		}
		pid, err := strconv.Atoi(m[2])
		if err != nil || pid <= 0 {
			continue
		}
		if session.ProcessAlive(pid) && isSlotRun(pid) {
			live = append(live, ln)
		}
	}
	return live
}

// isSlotRun reports whether pid's command line runs a program named slot-run,
// directly or as the script of its interpreter (slot-run is a python3 script).
func isSlotRun(pid int) bool {
	out, err := exec.Command("/bin/ps", "-p", strconv.Itoa(pid), "-o", "command=").Output()
	if err != nil {
		return false
	}
	f := strings.Fields(string(out))
	for i := 0; i < len(f) && i < 2; i++ {
		if filepath.Base(f[i]) == "slot-run" {
			return true
		}
	}
	return false
}

// upgradeHoldOut is where the deferral note goes (a test reads it).
var upgradeHoldOut io.Writer = os.Stdout

// upgradeHeld reports whether a live heavy run holds the upgrade of the
// session's daemon, and prints the deferral so every one is on record.
func upgradeHeld(ryshDir, name string) bool {
	holds := upgradeHolds(ryshDir)
	if len(holds) == 0 {
		return false
	}
	// Each line quoted: a label is file text and must not reach the terminal
	// raw (security-lead 15628 LOW-1: ESC and other control bytes).
	quoted := make([]string, len(holds))
	for i, h := range holds {
		quoted[i] = strconv.Quote(h)
	}
	fmt.Fprintf(upgradeHoldOut, "[upgrade of session %q held: %d heavy run(s) in %q (%s); attaching to the running daemon — re-run with --upgrade --force to restart now]\n",
		name, len(holds), filepath.Join(ryshDir, "upgrade-hold"), strings.Join(quoted, "; "))
	return true
}
