// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"testing"

	"github.com/nats-io/nats.go"
)

// P3c-3 CLI half (security-lead ledger 358; server half by server-core): the
// sender of a share command is the user rysh-server vouches for, in the
// Rysh-Share-Sender header it stamps (a client cannot set it). The payload's
// sender_id is a claim and is never taken; a missing header (an older server)
// is unknown.
func TestP3c3SenderComesFromTheServerHeaderOnly(t *testing.T) {
	body := []byte(`{"command_id":"c1","command_type":"exec_shell","payload":"ls","sender_id":"forged-user","sender_name":"Alice"}`)

	m := &nats.Msg{Data: body, Header: nats.Header{}}
	m.Header.Set(shareCommandSenderHeader, "user-42")
	cmd, err := remoteShareCommand(m, "share-1")
	if err != nil {
		t.Fatal(err)
	}
	if cmd.SenderID != "user-42" || cmd.ShareID != "share-1" || cmd.Payload != "ls" {
		t.Fatalf("with the server header: %+v", cmd)
	}
	if cmd.SenderName != "Alice" {
		t.Fatalf("SenderName stays display-only from the payload: %+v", cmd)
	}

	cmd, err = remoteShareCommand(&nats.Msg{Data: body}, "share-1")
	if err != nil {
		t.Fatal(err)
	}
	if cmd.SenderID != "" {
		t.Fatalf("without the header the payload's sender_id was taken: %q", cmd.SenderID)
	}

	if _, err := remoteShareCommand(&nats.Msg{Data: []byte("not json")}, "share-1"); err == nil {
		t.Fatal("an invalid command must be an error")
	}
}

// RT-2 (security-lead ledger 366 note): a message on a share's command subject
// without a command_type is not a command (e.g. a buffer reply a member
// pointed at .command via reply-to); it is refused at parse, never routed.
func TestRT2ShareCommandWithoutATypeIsRefused(t *testing.T) {
	for _, body := range []string{
		`{"share_id":"s","shell":"x","ai":"","chat":"","rysh":""}`,
		`{"command_type":"","payload":"ls"}`,
		`{"command_type":"  ","payload":"ls"}`,
	} {
		if _, err := remoteShareCommand(&nats.Msg{Data: []byte(body)}, "share-1"); err == nil {
			t.Errorf("a command without a type was accepted: %s", body)
		}
	}
}
