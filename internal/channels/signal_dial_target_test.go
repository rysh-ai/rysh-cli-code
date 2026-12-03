// SPDX-License-Identifier: Apache-2.0

package channels

import "testing"

// WIN-P P4 (G10 run 20261120T151045Z: signal_link_test.go:63 "dial tcp
// C:\...\s.sock: unknown port"): a Windows socket path has a drive colon, so
// it was dialled as host:port TCP. Any absolute path, POSIX or Windows, is a
// UNIX socket (AF_UNIX works on Windows 10 1803+); only host:port is TCP.
func TestSignalDialTargetWindowsPaths(t *testing.T) {
	for addr, want := range map[string]string{
		`C:\Windows\SystemTemp\s1\s.sock`: "unix",
		`c:/Users/me/signal.sock`:         "unix",
		`\\?\C:\long\s.sock`:              "unix",
		`\\server\share\s.sock`:           "unix",
		"/tmp/s.sock":                     "unix",
		"s.sock":                          "unix",
		"127.0.0.1:7583":                  "tcp",
		"localhost:7583":                  "tcp",
		"[::1]:7583":                      "tcp",
		"signal.internal:7583":            "tcp",
	} {
		if network, address := signalDialTarget(addr); network != want || address != addr {
			t.Errorf("signalDialTarget(%q) = %s %q, want %s", addr, network, address, want)
		}
	}
}
