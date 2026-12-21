// SPDX-License-Identifier: Apache-2.0

package gateway

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	sharedmsg "github.com/rysh-ai/rysh-cli-shared/msg"

	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// T3-6: the history batch names its machine (so two machines of one member
// add up on the server) and carries the newest limit readings.

func oneLimit() []sharedmsg.GatewayLimitReading {
	at := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	return []sharedmsg.GatewayLimitReading{{Harness: "codex", Window: "primary", WindowMinutes: 300, UsedPercent: 60, ResetsAt: at.Add(time.Hour), ObservedAt: at}}
}

const testMachineKey = "0123456789abcdef0123456789abcdef"

func TestHistoryBatchNamesTheMachineAndCarriesLimits(t *testing.T) {
	c, _ := historyClient(t, http.StatusOK, `{"upload":true}`)
	c.SetHistorySource(twoDays)
	c.SetLimitsSource(oneLimit)
	c.SetMachineKey(testMachineKey)
	c.PullHistorySetting(context.Background())
	var sent []*sharedmsg.MsgGatewayUsageBatch
	c.publish = func(b *sharedmsg.MsgGatewayUsageBatch) error { sent = append(sent, b); return nil }
	c.QueueHistory()
	c.Flush()
	if len(sent) != 1 || sent[0].MachineKey != testMachineKey || len(sent[0].Limits) != 1 || sent[0].Limits[0].UsedPercent != 60 {
		t.Fatalf("batches = %+v", sent)
	}
}

func TestLimitsStayHomeWhileHistoryIsOff(t *testing.T) {
	c, _ := historyClient(t, http.StatusOK, `{"upload":false}`)
	c.SetHistorySource(twoDays)
	c.SetLimitsSource(oneLimit)
	c.SetMachineKey(testMachineKey)
	c.PullHistorySetting(context.Background())
	var sent []*sharedmsg.MsgGatewayUsageBatch
	c.publish = func(b *sharedmsg.MsgGatewayUsageBatch) error { sent = append(sent, b); return nil }
	c.QueueHistory()
	c.Flush()
	if len(sent) != 0 {
		t.Fatalf("a batch went out with history off: %+v", sent[0])
	}
}

func TestLimitsAreKeptWhenThePublishFails(t *testing.T) {
	c, _ := historyClient(t, http.StatusOK, `{"upload":true}`)
	c.SetHistorySource(func(int) []sharedmsg.GatewayModelDay { return nil })
	c.SetLimitsSource(oneLimit)
	c.SetMachineKey(testMachineKey)
	c.PullHistorySetting(context.Background())
	fail := true
	var sent []*sharedmsg.MsgGatewayUsageBatch
	c.publish = func(b *sharedmsg.MsgGatewayUsageBatch) error {
		if fail {
			return errNoPublisher
		}
		sent = append(sent, b)
		return nil
	}
	c.QueueHistory()
	c.Flush()
	fail = false
	c.Flush()
	if len(sent) != 1 || len(sent[0].Limits) != 1 || sent[0].MachineKey != testMachineKey {
		t.Fatalf("after a failed publish the limits must go next: %+v", sent)
	}
}

// The key is stable per (machine, workspace), differs per workspace, and
// the secret behind it is 0600 and never read through a symlink.
func TestMachineKeyIsStablePerWorkspaceAndOpaque(t *testing.T) {
	dir := t.TempDir()
	a1, err := MachineKey(dir, "ws-a")
	if err != nil {
		t.Fatal(err)
	}
	a2, _ := MachineKey(dir, "ws-a")
	b, _ := MachineKey(dir, "ws-b")
	if a1 != a2 || a1 == b || !sharedmsg.MachineKeyValid(a1) || !sharedmsg.MachineKeyValid(b) {
		t.Fatalf("keys a1 %q a2 %q b %q", a1, a2, b)
	}
	fi, err := os.Stat(filepath.Join(dir, machineSecretFile))
	if err != nil || wintest.PermDiffers(t, fi.Mode(), 0o600) {
		t.Fatalf("secret file: %v %v", fi, err)
	}
	if runtime.GOOS == "windows" { // owner-only by DACL there
		if err := privfile.Check(filepath.Join(dir, machineSecretFile)); err != nil {
			t.Fatalf("secret file not owner-only: %v", err)
		}
	}
	other := t.TempDir()
	if other2, _ := MachineKey(other, "ws-a"); other2 == a1 {
		t.Fatalf("two machines (two secrets) gave the same key")
	}
	link := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, machineSecretFile), filepath.Join(link, machineSecretFile)); err != nil {
		t.Fatal(err)
	}
	if k, err := MachineKey(link, "ws-a"); err == nil || k != "" {
		t.Fatalf("a symlinked secret gave key %q", k)
	}
}

// MS-1 (security-lead ledger 1057): a machine secret that others can read is
// refused, never used; the batch then names no machine.
func TestMachineSecretReadableByOthersIsRefused(t *testing.T) {
	dir := t.TempDir()
	if _, err := MachineKey(dir, "ws-a"); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0o644, 0o640, 0o604} {
		if err := os.Chmod(filepath.Join(dir, machineSecretFile), mode); err != nil {
			t.Fatal(err)
		}
		// On Windows a chmod sets no group/other bits (the DACL is the rule
		// there), so the file is not readable by others and nothing is
		// refused: that case is NOT CHECKED, never passed.
		if !wintest.PermHas(t, mode, 0o077, false) {
			continue
		}
		if k, err := MachineKey(dir, "ws-a"); err == nil || k != "" {
			t.Fatalf("mode %o: key %q err %v, want refused", mode, k, err)
		}
	}
}

// cli-core T3-6 review (LOW): the secret appears whole or not at all. A write
// that fails half way leaves no machine-secret behind, so the next start makes
// a fresh one instead of failing "unreadable" for good.
func TestMachineSecretFailedWriteLeavesNoShortFile(t *testing.T) {
	dir := t.TempDir()
	orig := writeSecret
	t.Cleanup(func() { writeSecret = orig })
	writeSecret = func(f *os.File, s string) error {
		_, _ = f.WriteString(s[:10])
		return errors.New("disk full")
	}
	if k, err := MachineKey(dir, "ws-a"); err == nil || k != "" {
		t.Fatalf("failed write: key %q err %v, want an error", k, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, machineSecretFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a half-written secret was left behind: %v", err)
	}
	writeSecret = orig
	k, err := MachineKey(dir, "ws-a")
	if err != nil || !sharedmsg.MachineKeyValid(k) {
		t.Fatalf("after the failed write: key %q err %v, want a fresh key", k, err)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("dir holds %d entries, want only machine-secret (no temp left)", len(ents))
	}
}
