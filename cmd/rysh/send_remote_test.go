// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// fakeSSH writes a script that records its argv (one per line) and answers
// with the given stderr and exit code, like ssh running the remote command.
func fakeSSH(t *testing.T, stderr string, code int) (bin, argvFile string) {
	t.Helper()
	wintest.NeedScriptExec(t)
	dir := t.TempDir()
	argvFile = filepath.Join(dir, "argv")
	bin = filepath.Join(dir, "ssh")
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > '" + argvFile + "'\n" +
		"printf 'sent to workspace\\n'\nprintf '%s' '" + stderr + "' >&2\nexit " + strconv.Itoa(code) + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, argvFile
}

func TestSendHostRunsRemoteSendOverSSH(t *testing.T) {
	bin, argvFile := fakeSSH(t, "", 0)
	remoteSendSSHBinary = bin
	t.Cleanup(func() { remoteSendSSHBinary = "" })
	var out, errb bytes.Buffer
	code, err := runRemoteSend([]string{"send", "dev", "make test; echo $(id)", "--host", "devbox", "--dir", "/home/me/work", "--mode", "shell"}, &out, &errb)
	if err != nil || code != 0 {
		t.Fatalf("code %d err %v stderr %q", code, err, errb.String())
	}
	argv, _ := os.ReadFile(argvFile)
	lines := strings.Split(strings.TrimSpace(string(argv)), "\n")
	if !strings.Contains(string(argv), "StrictHostKeyChecking=yes") || !strings.Contains(string(argv), "BatchMode=yes") {
		t.Errorf("hardening missing: %q", argv)
	}
	if got := lines[len(lines)-1]; got != "cd '/home/me/work' && exec rysh_local send 'dev' 'make test; echo $(id)' --mode 'shell'" {
		t.Errorf("remote command = %q", got)
	}
	if !strings.Contains(out.String(), "sent to workspace") {
		t.Errorf("remote stdout not passed through: %q", out.String())
	}
}

func TestSendHostReportsSSHFailures(t *testing.T) {
	bin, _ := fakeSSH(t, "Host key verification failed.", 255)
	remoteSendSSHBinary = bin
	t.Cleanup(func() { remoteSendSSHBinary = "" })
	var out, errb bytes.Buffer
	code, err := runRemoteSend([]string{"send", "dev", "x", "--host", "devbox"}, &out, &errb)
	if code == 0 || err == nil || !strings.Contains(err.Error(), "host key not verified") {
		t.Fatalf("code %d err %v", code, err)
	}
}

func TestSendHostRefusesBeforeSSH(t *testing.T) {
	bin, argvFile := fakeSSH(t, "", 0)
	remoteSendSSHBinary = bin
	t.Cleanup(func() { remoteSendSSHBinary = "" })
	for _, args := range [][]string{
		{"send", "dev", "x", "--host", "-oProxyCommand=evil"},
		{"send", "dev", "x", "--host", "devbox", "--mode", "root"},
		{"send", "dev", "--host", "devbox"},
	} {
		var out, errb bytes.Buffer
		if code, err := runRemoteSend(args, &out, &errb); err == nil || code == 0 {
			t.Errorf("%v accepted", args)
		}
	}
	if _, err := os.Stat(argvFile); err == nil {
		t.Error("ssh ran for a refused send")
	}
}
