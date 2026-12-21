// SPDX-License-Identifier: Apache-2.0

package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// F-124 BUS-PANE-CRED BC-2 (T2 ledger 1846, design r3): a sandboxed pane must
// not reach the daemon's control socket, which would hand it what the pane
// credential takes away. The peer coordination runtime listens on
// /tmp/rysh-peer-<uid>/<id>.sock (internal/peercoord/runtime.go), outside
// $HOME, so the $HOME deny does not cover it.
func peerSocketDir() string { return filepath.Join("/tmp", fmt.Sprintf("rysh-peer-%d", os.Getuid())) }

func TestAgentSandboxDeniesTheControlSocket(t *testing.T) {
	sp := SensitivePaths("/home/u")
	want := []string{peerSocketDir()}
	if r, err := filepath.EvalSymlinks("/tmp"); err == nil && r != "/tmp" {
		want = append(want, filepath.Join(r, filepath.Base(peerSocketDir()))) // macOS /private/tmp
	}
	for _, w := range want {
		found := false
		for _, p := range sp {
			if p == w {
				found = true
			}
		}
		if !found {
			t.Errorf("SensitivePaths misses the control socket dir %s", w)
		}
	}
}

// Guard (passes today): the macOS profile closes every unix socket but the
// system resolver and syslog, so no allow re-opens the control socket.
func TestMacOSSandboxCannotConnectToTheControlSocket(t *testing.T) {
	needMacOSPlan(t)
	l := newLayout(t)
	agent := installAgent(t, filepath.Join(l.root, "opt", "bin"))
	plan, err := macPlan(t, l, agent, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(plan.SBPL, "\n") {
		if strings.HasPrefix(line, "(allow") && strings.Contains(line, "rysh-peer-") {
			t.Errorf("profile allows the control socket: %s", line)
		}
	}
	if plan.SBPL != "" && !strings.Contains(plan.SBPL, `(deny network-outbound (subpath "/"))`) && !strings.Contains(plan.SBPL, "(deny network*)") {
		t.Error("profile does not close unix sockets")
	}
}
