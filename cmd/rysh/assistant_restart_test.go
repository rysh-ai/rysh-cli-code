// SPDX-License-Identifier: Apache-2.0

package main

// Design 144 D10 m3b (2026-12-14): a hosted assistant's model key reaches the
// daemon only through the environment it was started with, and the credentials
// proxy hands out a new placeholder on every sandbox start, a memory resume
// included. `--start` alone reuses a live daemon, so the restored daemon would
// keep the revoked placeholder. `--start --restart` stops this directory's
// live daemon first and spawns a fresh one that reads the new environment.
//   R1 live + --start --restart: stop once, then one spawn, then the humanoid
//      spawn and channel start in the new daemon;
//   R2 live + --start: reuse, no stop, no spawn (today's behaviour kept);
//   R3 not live + --start --restart: nothing to stop, one spawn;
//   R4 --restart without --start (no TTY): no stop, no spawn, commands printed.

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/session"
)

// restartSeams records stops; a stop marks the record stopped, as the real
// stopSession does, so the spawn path sees no live daemon afterwards.
func restartSeams(t *testing.T) *[]string {
	t.Helper()
	var st []string
	prev := assistantStopSession
	assistantStopSession = func(store *session.Store, name string) error {
		st = append(st, name)
		rec, err := store.Get(name)
		if err != nil {
			return err
		}
		rec.State, rec.PID = "stopped", 0
		_, err = store.Upsert(rec)
		return err
	}
	t.Cleanup(func() { assistantStopSession = prev })
	return &st
}

func runRestartCase(t *testing.T, live bool, extra ...string) (stops, spawned, cmds []string, out string, err error) {
	t.Helper()
	setupWorkspace(t)
	if live {
		writeLiveRecord(t, "m3b", mustGetwd())
	}
	// The bus answers for m3b only while its daemon runs (one responder, ours).
	responders := 0
	if live {
		responders = 1
	}
	sp, cm := e33SessionSeams(t, responders)
	st := restartSeams(t)
	args := append(append(setupHeadlessArgs(), "--session", "m3b", "--no-verify"), extra...)
	out = captureStdout(t, func() { err = runAssistantWith(config.Load(), "", args, e33SetupEnv()) })
	return *st, *sp, *cm, out, err
}

func TestAssistantRestartReplacesLiveDaemon(t *testing.T) {
	stops, spawned, cmds, out, err := runRestartCase(t, true, "--start", "--restart")
	if err != nil {
		t.Fatalf("err %v\n%s", err, masked(out))
	}
	if len(stops) != 1 || stops[0] != "m3b" || len(spawned) != 1 || spawned[0] != "m3b" {
		t.Fatalf("stops %q spawned %q, want one stop then one spawn of m3b\n%s", stops, spawned, masked(out))
	}
	if len(cmds) < 2 || !strings.HasPrefix(cmds[0], "m3b: humanoid spawn ") || cmds[1] != "m3b: humanoid channel start assistant telegram" {
		t.Errorf("cmds %q, want humanoid spawn then channel start in the new daemon", cmds)
	}
}

func TestAssistantStartWithoutRestartReusesLiveDaemon(t *testing.T) {
	stops, spawned, cmds, out, err := runRestartCase(t, true, "--start")
	if err != nil || len(stops) != 0 || len(spawned) != 0 || len(cmds) == 0 {
		t.Fatalf("err %v stops %q spawned %q cmds %q, want reuse\n%s", err, stops, spawned, cmds, masked(out))
	}
}

func TestAssistantRestartWithNoLiveDaemonSpawnsOnce(t *testing.T) {
	stops, spawned, _, out, err := runRestartCase(t, false, "--start", "--restart")
	if err != nil || len(stops) != 0 || len(spawned) != 1 {
		t.Fatalf("err %v stops %q spawned %q, want no stop and one spawn\n%s", err, stops, spawned, masked(out))
	}
}

func TestAssistantRestartWithoutStartTouchesNothing(t *testing.T) {
	stops, spawned, cmds, out, err := runRestartCase(t, true, "--restart")
	if err != nil || len(stops) != 0 || len(spawned) != 0 || len(cmds) != 0 {
		t.Fatalf("err %v stops %q spawned %q cmds %q, want nothing started or stopped\n%s", err, stops, spawned, cmds, masked(out))
	}
}
