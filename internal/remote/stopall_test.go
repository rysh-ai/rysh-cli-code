// SPDX-License-Identifier: Apache-2.0

package remote

import (
	"slices"
	"testing"
)

// SC-E3: stop every agent on another machine, over the same ssh as send --host.
func TestStopAllSSHArgs(t *testing.T) {
	args, err := StopAllSSHArgs(SSHOptions{Host: "devbox", RemoteDir: "/home/me/work"})
	if err != nil {
		t.Fatal(err)
	}
	base, _ := SSHArgs(SSHOptions{Host: "devbox"})
	if got, want := args[:slices.Index(args, "--")], base[:slices.Index(base, "--")]; !slices.Equal(got, want) {
		t.Fatalf("options %v differ from SSHArgs %v", got, want)
	}
	if got := args[len(args)-1]; got != "cd '/home/me/work' && exec rysh_local exec -- '##agents stop-all'" {
		t.Fatalf("remote command = %q", got)
	}
	if _, err := StopAllSSHArgs(SSHOptions{Host: "-oProxyCommand=x"}); err == nil {
		t.Error("an option-shaped host was accepted")
	}
}
