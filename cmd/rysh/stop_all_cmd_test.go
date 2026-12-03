// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestStopAllHostRunsTheFixedRemoteCommand(t *testing.T) {
	bin, argvFile := fakeSSH(t, "", 0)
	remoteSendSSHBinary = bin
	t.Cleanup(func() { remoteSendSSHBinary = "" })
	var out, errb bytes.Buffer
	code, err := runStopAllHost([]string{"stop-all", "--host", "devbox", "--dir", "/w"}, &out, &errb)
	if err != nil || code != 0 {
		t.Fatalf("code %d err %v", code, err)
	}
	argv, _ := os.ReadFile(argvFile)
	lines := strings.Split(strings.TrimSpace(string(argv)), "\n")
	if got := lines[len(lines)-1]; got != "cd '/w' && exec rysh_local exec -- '##agents stop-all'" {
		t.Errorf("remote command = %q", got)
	}
	if !strings.Contains(string(argv), "StrictHostKeyChecking=yes") {
		t.Errorf("hardening missing: %q", argv)
	}
	if _, err := runStopAllHost([]string{"stop-all", "--host", "devbox", "extra"}, &out, &errb); err == nil {
		t.Error("a stray argument was accepted")
	}
}
