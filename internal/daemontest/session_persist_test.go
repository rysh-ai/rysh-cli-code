// SPDX-License-Identifier: Apache-2.0

package daemontest_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/daemontest"
)

// session-persist (rr-order-193): a restart must bring a session back as it
// was — tabs, lanes, stacks, pane ids and order, given-names, pane meta, the
// active pane and ##cron — not just the pane ids. The founder's session lost
// names, meta, claudes and every cron job on the v0.2.18 reload (11-12), and
// came back with an empty layout after the 10-09 reboot.
//
// No pane here carries agent.native: the resume sweep would start a real
// claude in it. claude.session_id alone is inert and still round-trips.

var spTabID = regexp.MustCompile(`id=([0-9a-f-]{36})`)

// spWaitFor re-runs a command until its output satisfies ok.
func spWaitFor(t *testing.T, s *daemontest.Session, command string, ok func(string) bool) string {
	t.Helper()
	var out string
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var code int
		out, code = s.Exec(t, command)
		if code == 0 && ok(out) {
			return out
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("%q never satisfied the check; last output:\n%s", command, out)
	return out
}

// spBuild gives a fresh session a layout worth losing: two tabs, two lanes,
// a stack of two, every pane named and stamped, and a cron job.
func spBuild(t *testing.T, s *daemontest.Session) {
	t.Helper()
	s.MustSucceed(t, "##new lane")
	s.MustSucceed(t, "##new pane")
	s.MustSucceed(t, "##new stack 1")
	s.MustSucceed(t, "##new tab")
	s.MustSucceed(t, "##new pane")
	i := 0
	for _, tab := range spTabs(t, s) {
		for _, id := range paneIDsIn(t, s, tab) {
			i++
			name := "sp-worker-" + string(rune('a'+i))
			s.MustSucceed(t, "##pane name "+id+" "+name)
			s.MustSucceed(t, "##pane meta --pane "+id+" set sp.marker m-"+name)
			s.MustSucceed(t, "##pane meta --pane "+id+" set claude.session_id 0f0f0f0f-0000-4000-8000-00000000000"+string(rune('0'+i%10)))
		}
	}
	s.MustSucceed(t, `##cron add sp-nightly "30 2 * * *" --mode shell echo nightly`)
	// Names and meta are applied by the panes on their own goroutines.
	spWaitFor(t, s, "##tab list", func(string) bool { return strings.Count(spDump(t, s), "sp.marker=m-") == i })
}

func spTabs(t *testing.T, s *daemontest.Session) []string {
	t.Helper()
	var ids []string
	for _, m := range spTabID.FindAllStringSubmatch(s.MustSucceed(t, "##tab list"), -1) {
		ids = append(ids, m[1])
	}
	if len(ids) == 0 {
		t.Fatal("##tab list shows no tab ids")
	}
	return ids
}

// spDump is the session as a human would check it after a restart: every
// tab's panes with names, meta, lanes, stacks, order and the active marker,
// plus the cron jobs.
func spDump(t *testing.T, s *daemontest.Session) string {
	t.Helper()
	var b strings.Builder
	for _, tab := range spTabs(t, s) {
		b.WriteString(s.MustSucceed(t, "##pane list --meta --tab "+tab))
	}
	for _, line := range strings.Split(s.MustSucceed(t, "##cron list"), "\n") {
		if f := strings.Fields(line); len(f) > 0 && strings.HasPrefix(f[0], "sp-") {
			b.WriteString(f[0] + " " + f[1] + "\n")
		}
	}
	return b.String()
}

// spFresh boots the session under test. RYSH_SP_RED_REF=<ref> runs it on a
// binary built from that ref instead of this tree (with RYSH_SP_RED_SHARED,
// default the same tag) — the RED evidence for these tests on code that does
// not have the fix. Test-only; offline, from the module cache.
func spFresh(t *testing.T) *daemontest.Session {
	t.Helper()
	ref := strings.TrimSpace(os.Getenv("RYSH_SP_RED_REF"))
	if ref == "" {
		return daemontest.Fresh(t)
	}
	shared := strings.TrimSpace(os.Getenv("RYSH_SP_RED_SHARED"))
	if shared == "" {
		shared = ref
	}
	return daemontest.FreshWithBinary(t, daemontest.BinaryAt(t, ref, shared))
}

func spRestart(t *testing.T, s *daemontest.Session) {
	t.Helper()
	out, code := s.CLI(t, "restart", s.Name)
	if code != 0 {
		t.Fatalf("rysh restart exited %d:\n%s", code, out)
	}
	s.WaitReady(t)
}

// spSettled waits until the restored session reads the same twice in a row:
// panes apply restored state asynchronously.
func spSettled(t *testing.T, s *daemontest.Session, want string) string {
	t.Helper()
	var got string
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if got = spDump(t, s); got == want {
			return got
		}
		time.Sleep(300 * time.Millisecond)
	}
	return got
}

func TestSessionRestartKeepsTheWholeSession(t *testing.T) {
	s := spFresh(t)
	spBuild(t, s)
	before := spDump(t, s)

	spRestart(t, s)

	// rysh restart asked the old daemon for a snapshot before stopping it.
	snaps, _ := filepath.Glob(filepath.Join(s.Dir, ".rysh", "sessions", s.Name, "manifest", "snapshot-*.json"))
	found := false
	for _, f := range snaps {
		if data, err := os.ReadFile(f); err == nil && strings.Contains(string(data), `"reason": "restart"`) {
			found = true
		}
	}
	if !found {
		t.Errorf("no restart snapshot under the session's manifest dir (found %v)", snaps)
	}

	if after := spSettled(t, s, before); after != before {
		t.Fatalf("the session did not come back as it was.\nBEFORE:\n%s\nAFTER:\n%s", before, after)
	}
}

// TestSessionRebuiltWhenItsStoreIsLost is the 10-09 shape: the daemon comes
// back over a JetStream store that does not have the session at all.
func TestSessionRebuiltWhenItsStoreIsLost(t *testing.T) {
	s := spFresh(t)
	spBuild(t, s)
	s.MustSucceed(t, "##rysh snapshot")
	before := spDump(t, s)

	if out, code := s.CLI(t, "stop", s.Name); code != 0 {
		t.Fatalf("rysh stop exited %d:\n%s", code, out)
	}
	store := filepath.Join(s.Dir, ".rysh", "nats")
	if err := os.Rename(store, store+".lost"); err != nil {
		t.Fatalf("move the store aside: %v", err)
	}
	spRestart(t, s)

	if after := spSettled(t, s, before); after != before {
		t.Fatalf("a lost store was not rebuilt from the session manifest.\nBEFORE:\n%s\nAFTER:\n%s", before, after)
	}
}

// TestSessionRestoreFromSnapshot: ##rysh restore puts names, meta and cron
// back onto a live session; it fills gaps, and --force also replaces.
func TestSessionRestoreFromSnapshot(t *testing.T) {
	s := spFresh(t)
	spBuild(t, s)
	out := s.MustSucceed(t, "##rysh snapshot")
	const written = "session snapshot written: "
	i := strings.Index(out, written)
	if i < 0 {
		t.Fatalf("##rysh snapshot:\n%s", out)
	}
	// Restore THIS snapshot, not "latest": the daemon rewrites latest.json on
	// its minute tick, and a tick between the damage below and the restore
	// makes latest the damaged session (a 1-in-3 flake under load, 11-13).
	snap := strings.TrimSpace(strings.SplitN(out[i+len(written):], "\n", 2)[0])
	before := spDump(t, s)

	tab := spTabs(t, s)[0]
	ids := paneIDsIn(t, s, tab)
	for _, id := range ids {
		s.MustSucceed(t, "##pane meta --pane "+id+" delete sp.marker")
	}
	s.MustSucceed(t, "##pane name "+ids[0]+" renamed-by-hand")
	s.MustSucceed(t, "##cron rm sp-nightly")
	spWaitFor(t, s, "##pane list --meta --tab "+tab, func(o string) bool { return !strings.Contains(o, "sp.marker=") })

	gapped := spDump(t, s)
	if dry := s.MustSucceed(t, "##rysh restore "+snap+" --dry-run"); !strings.Contains(dry, "would restore") {
		t.Fatalf("--dry-run:\n%s", dry)
	}
	time.Sleep(time.Second) // anything a dry run wrongly sent has landed by now
	if got := spDump(t, s); got != gapped {
		t.Fatalf("--dry-run changed the session.\nBEFORE:\n%s\nAFTER:\n%s", gapped, got)
	}

	s.MustSucceed(t, "##rysh restore "+snap)
	restored := func(o string) bool {
		return strings.Count(o, "sp.marker=m-") == strings.Count(before, "sp.marker=m-") && strings.Contains(o, "sp-nightly")
	}
	var after string
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(300 * time.Millisecond) {
		if after = spDump(t, s); restored(after) {
			break
		}
	}
	if !restored(after) {
		t.Fatalf("restore did not bring back meta and cron:\n%s", after)
	}
	if !strings.Contains(after, "renamed-by-hand") {
		t.Fatal("restore without --force replaced a live name")
	}

	s.MustSucceed(t, "##rysh restore "+snap+" --force")
	if after = spSettled(t, s, before); after != before {
		t.Fatalf("restore --force did not put the session back.\nBEFORE:\n%s\nAFTER:\n%s", before, after)
	}
}

// TestSessionUpgradeFromPreviousRelease is the founder's path: a session made
// by the previous release, restarted by the new binary (rysh restart, as
// .rysh/bin/restart-macminim5-from-terminal.sh does). Opt-in, because it
// builds a second rysh: RYSH_SP_OLD_REF=v0.2.18 (and RYSH_SP_OLD_SHARED, the
// rysh-shared version it pins, default the same tag) — offline, from the
// module cache.
func TestSessionUpgradeFromPreviousRelease(t *testing.T) {
	ref := strings.TrimSpace(os.Getenv("RYSH_SP_OLD_REF"))
	if ref == "" {
		t.Skip("set RYSH_SP_OLD_REF (e.g. v0.2.18) to run the upgrade case")
	}
	shared := strings.TrimSpace(os.Getenv("RYSH_SP_OLD_SHARED"))
	if shared == "" {
		shared = ref
	}
	newBin := daemontest.Binary(t)
	// RYSH_SP_NEW_REF replays a past upgrade exactly (the 11-12 one was
	// 83513fdf -> v0.2.18); unset, the new side is this tree.
	if nref := strings.TrimSpace(os.Getenv("RYSH_SP_NEW_REF")); nref != "" {
		nshared := strings.TrimSpace(os.Getenv("RYSH_SP_NEW_SHARED"))
		if nshared == "" {
			nshared = nref
		}
		newBin = daemontest.BinaryAt(t, nref, nshared)
	}
	oldBin := daemontest.BinaryAt(t, ref, shared)

	s := daemontest.FreshWithBinary(t, oldBin)
	spBuild(t, s)
	before := spDump(t, s)

	s.UseBinary(newBin)
	if out, code := s.CLI(t, "restart", s.Name); code != 0 {
		// rysh >= v0.2.14 will not stop a daemon from before v0.2.14 (it
		// cannot verify the pid). Stop it with its own binary, then start
		// the new one — the shape of the founder's 11-12 reload.
		if !strings.Contains(out, "older than v0.2.14") {
			t.Fatalf("rysh restart exited %d:\n%s", code, out)
		}
		t.Logf("new binary refused to stop the pre-v0.2.14 daemon; stopping it with its own binary")
		s.UseBinary(oldBin)
		if out, code := s.CLI(t, "stop", s.Name); code != 0 {
			t.Fatalf("old rysh stop exited %d:\n%s", code, out)
		}
		s.UseBinary(newBin)
		if out, code := s.CLI(t, "restart", s.Name); code != 0 {
			t.Fatalf("new rysh restart (start) exited %d:\n%s", code, out)
		}
	}
	s.WaitReady(t)

	if after := spSettled(t, s, before); after != before {
		t.Fatalf("upgrade %s -> this tree lost session state.\nBEFORE:\n%s\nAFTER:\n%s", ref, before, after)
	}
}
