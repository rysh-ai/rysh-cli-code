// SPDX-License-Identifier: Apache-2.0

package daemontest_test

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/daemontest"
)

// TestAgentsStopAllThroughTheDaemon is SC-E3's measurement: N agent panes
// (a long-running stand-in program in each, stamped as rysh-started agents)
// and one plain shell, then `##agents stop-all`. Every agent pane must be
// verified stopped, the shell untouched, and the time is logged as
// "MEASURE stop-all N=… stopped=… in …". N is 3 by default; the measured run
// sets RYSH_TEST_STOPALL_N (e.g. 12).
func TestAgentsStopAllThroughTheDaemon(t *testing.T) {
	n := 3
	if v, err := strconv.Atoi(os.Getenv("RYSH_TEST_STOPALL_N")); err == nil && v > 0 {
		n = v
	}
	s := daemontest.Fresh(t)
	for i := 0; i < n; i++ { // n agent panes + the first pane stays a plain shell
		s.MustSucceed(t, "##new pane")
	}
	ms := listPaneID.FindAllStringSubmatch(s.MustSucceed(t, "##pane list"), -1)
	if len(ms) < n+1 {
		t.Fatalf("want %d panes, ##pane list shows %d", n+1, len(ms))
	}
	shell := ms[0][1]
	var agents []string
	for _, m := range ms[1 : n+1] {
		agents = append(agents, m[1])
	}
	for _, id := range agents {
		if out, code := s.CLI(t, "exec", "--session", s.Name, "--pane-id", id, "--", "##pane meta set agent.native 1"); code != 0 {
			t.Fatalf("stamp %s: %d\n%s", id, code, out)
		}
	}
	running := func() int { return strings.Count(s.MustSucceed(t, "##pane list"), "running=sleep") }
	deadline := time.Now().Add(90 * time.Second)
	for attempt := 0; running() < n; attempt++ {
		if attempt%20 == 0 {
			for _, id := range agents {
				s.CLI(t, "send", s.Name, "sleep 600", "--pane", id, "--mode", "shell")
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d of %d stand-in agents started:\n%s", running(), n, s.MustSucceed(t, "##pane list"))
		}
		time.Sleep(300 * time.Millisecond)
	}

	start := time.Now()
	out := s.MustSucceed(t, "##agents stop-all")
	took := time.Since(start)
	if want := fmt.Sprintf("%d of %d agent panes stopped and VERIFIED", n, n); !strings.Contains(out, want) {
		t.Fatalf("stop-all receipt lacks %q:\n%s", want, out)
	}
	if strings.Contains(out, shell) {
		t.Errorf("the plain shell %s was a stop-all target:\n%s", shell, out)
	}
	if r := running(); r != 0 {
		t.Errorf("%d stand-in agents still running after stop-all", r)
	}
	t.Logf("MEASURE stop-all N=%d stopped=%d in %s (one machine; stand-in program: sleep; process-state verified)", n, n, took.Round(time.Millisecond))
}
