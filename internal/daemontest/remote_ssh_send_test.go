// SPDX-License-Identifier: Apache-2.0

package daemontest_test

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/daemontest"
	"github.com/rysh-ai/rysh-cli-code/internal/remote"
	"github.com/rysh-ai/rysh-cli-code/internal/remote/sshtest"
)

// TestRemoteSSHSendHost is SC-E10 over a real ssh: `rysh send --host` runs
// the remote rysh send through a real sshd and the line lands in a real pane.
func TestRemoteSSHSendHost(t *testing.T) {
	srv := sshtest.Start(t)
	s := daemontest.Fresh(t)
	o := sshOpts(t, srv, s)
	conn, err := remote.DialSSH(o)
	if err != nil {
		t.Fatal(err)
	}
	c := remote.NewClient(conn, remote.ClientOptions{AckTimeout: 10 * time.Second})
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := c.Handshake(ctx); err != nil {
		t.Fatalf("handshake over ssh: %v\nssh stderr: %s", err, conn.Stderr())
	}
	pane := firstPane(t, c)

	const marker = "sce10-send-host-5b7d"
	var out, errb bytes.Buffer
	code, err := remote.RunSend(o, remote.SendRequest{Session: s.Name, Input: "echo " + marker, Pane: pane, Mode: "shell"}, &out, &errb)
	if err != nil || code != 0 {
		t.Fatalf("send --host: code %d err %v\nstdout %s\nstderr %s", code, err, out.String(), errb.String())
	}
	waitScreen(t, c, pane, marker)
}
