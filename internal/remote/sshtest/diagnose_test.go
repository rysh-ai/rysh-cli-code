// SPDX-License-Identifier: Apache-2.0

package sshtest

import (
	"strings"
	"testing"
)

// E-109: a remote-ssh test that failed said only "the remote command never
// started", for a stalled first exec of a fresh executable (syspolicyd
// restarting under it, v0.2.24 cli-ci r3/r4) and for a broken login shell
// alike. The harness now says how far the attempt got.

func TestParseSSHDLogFindsTheLoginMilestones(t *testing.T) {
	log := "Server listening on 127.0.0.1 port 50022.\n" +
		"Accepted publickey for <user> from 127.0.0.1 port 50100 ssh2: ED25519 SHA256:x\n" +
		"Starting session: command for <user> from 127.0.0.1 port 50100 id 0\n"
	if a, s := parseSSHDLog(log); !a || !s {
		t.Errorf("parseSSHDLog = accepted %v, session %v; want both", a, s)
	}
	if a, s := parseSSHDLog("Server listening on 127.0.0.1 port 50022.\n"); a || s {
		t.Errorf("parseSSHDLog of a log with no login = accepted %v, session %v; want neither", a, s)
	}
}

func TestDiagnoseTellsALoginShellFailureFromAStalledExec(t *testing.T) {
	cases := []struct {
		name string
		o    observation
		want []string
		not  []string
	}{
		{"key refused", observation{},
			[]string{"never accepted the client key"}, []string{"stalled"}},
		{"no session", observation{accepted: true},
			[]string{"accepted the key but started no command session"}, []string{"stalled"}},
		{"login shell", observation{accepted: true, session: true, sysPolicyBefore: 300, sysPolicyAfter: 300},
			[]string{"login shell never ran the clean-env wrapper", "syspolicyd pid 300 (unchanged)"}, []string{"stalled"}},
		{"stalled exec", observation{accepted: true, session: true, wrapperPIDs: []int{4242},
			running: map[int]string{4242: "rysh U 0:00.00"}, sysPolicyBefore: 45386, sysPolicyAfter: 15522},
			[]string{"clean-env wrapper started 1 time(s)", "pid 4242 still running: rysh U 0:00.00",
				"stalled first exec of a fresh executable", "syspolicyd restarted during the test (pid 45386 -> 15522)"}, nil},
		{"ran and exited", observation{accepted: true, session: true, wrapperPIDs: []int{4242}},
			[]string{"clean-env wrapper started 1 time(s)", "pid 4242 is gone"}, []string{"stalled"}},
	}
	for _, c := range cases {
		got := diagnose(c.o)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: diagnose = %q, want it to say %q", c.name, got, w)
			}
		}
		for _, n := range c.not {
			if strings.Contains(got, n) {
				t.Errorf("%s: diagnose = %q, must not say %q", c.name, got, n)
			}
		}
	}
}
