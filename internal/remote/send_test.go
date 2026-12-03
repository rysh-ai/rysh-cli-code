// SPDX-License-Identifier: Apache-2.0

package remote

import (
	"slices"
	"strings"
	"testing"
)

func TestSendSSHArgsSharesTheHardening(t *testing.T) {
	args, err := SendSSHArgs(SSHOptions{Host: "devbox"}, SendRequest{Session: "dev", Input: "make test"})
	if err != nil {
		t.Fatal(err)
	}
	base, err := SSHArgs(SSHOptions{Host: "devbox"})
	if err != nil {
		t.Fatal(err)
	}
	// Everything before "--" (the ssh options) is identical to remote panes'.
	if got, want := args[:slices.Index(args, "--")], base[:slices.Index(base, "--")]; !slices.Equal(got, want) {
		t.Fatalf("send options %v differ from SSHArgs %v", got, want)
	}
	if slices.Contains(args, "-i") || slices.Contains(args, "StrictHostKeyChecking=no") {
		t.Fatalf("forbidden option in %v", args)
	}
	i := slices.Index(args, "--")
	if args[i+1] != "devbox" || len(args) != i+3 {
		t.Fatalf("host and one remote command must follow --: %v", args)
	}
	if got := args[len(args)-1]; got != "rysh_local send 'dev' 'make test'" {
		t.Fatalf("remote command = %q", got)
	}
}

func TestSendSSHArgsQuotesHostileInput(t *testing.T) {
	for _, in := range []string{`'; rm -rf / #`, `$(id)`, "a\nb", "`id`", `"x" && y`} {
		args, err := SendSSHArgs(SSHOptions{Host: "devbox", RemoteDir: "/home/me/my work"},
			SendRequest{Session: "dev", Input: in, Pane: "p-1", Mode: "prompt"})
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		remote := args[len(args)-1]
		want := "cd '/home/me/my work' && exec rysh_local send 'dev' " + shellQuote(in) + " --pane 'p-1' --mode 'prompt'"
		if remote != want {
			t.Errorf("input %q:\n got %q\nwant %q", in, remote, want)
		}
		if got := unquoteSingle(t, shellQuote(in)); got != in {
			t.Errorf("quoting is not lossless: %q -> %q", in, got)
		}
	}
}

// unquoteSingle undoes shellQuote the way a POSIX shell reads it.
func unquoteSingle(t *testing.T, q string) string {
	t.Helper()
	var b strings.Builder
	in := false
	for i := 0; i < len(q); i++ {
		c := q[i]
		switch {
		case c == '\'':
			in = !in
		case !in && c == '\\' && i+1 < len(q):
			i++
			b.WriteByte(q[i])
		case in:
			b.WriteByte(c)
		default:
			t.Fatalf("unquoted byte %q in %q", c, q)
		}
	}
	return b.String()
}

func TestSendSSHArgsRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		o SSHOptions
		r SendRequest
	}{
		"host option":  {SSHOptions{Host: "-oProxyCommand=x"}, SendRequest{Session: "dev", Input: "x"}},
		"no session":   {SSHOptions{Host: "devbox"}, SendRequest{Input: "x"}},
		"bad session":  {SSHOptions{Host: "devbox"}, SendRequest{Session: "a b", Input: "x"}},
		"empty input":  {SSHOptions{Host: "devbox"}, SendRequest{Session: "dev"}},
		"bad mode":     {SSHOptions{Host: "devbox"}, SendRequest{Session: "dev", Input: "x", Mode: "root"}},
		"bad pane":     {SSHOptions{Host: "devbox"}, SendRequest{Session: "dev", Input: "x", Pane: "-x;y"}},
		"newline path": {SSHOptions{Host: "devbox", RemoteDir: "a\nb"}, SendRequest{Session: "dev", Input: "x"}},
		"long input":   {SSHOptions{Host: "devbox"}, SendRequest{Session: "dev", Input: strings.Repeat("x", SendInputMax+1)}},
	} {
		if _, err := SendSSHArgs(c.o, c.r); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
