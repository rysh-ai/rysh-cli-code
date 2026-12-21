// SPDX-License-Identifier: Apache-2.0

package channels

// security-lead 16222: LOW-1 a draft being sent cannot be sent twice or
// discarded until the send ends; a failed send can be tried again; LOW-2 Get
// and List hand out copies, so nobody edits a draft past the lock.

import (
	"errors"
	"testing"
)

func TestADraftBeingSentIsNotSentTwice(t *testing.T) {
	ds := NewDraftStore()
	id := ds.Create("email", "ana@x", "s", "A", "")
	dg := DraftDigest("ana@x", "s", "A", "", nil)
	if _, err := ds.ApproveIfDigest(id, dg); err != nil {
		t.Fatal(err)
	}
	if _, err := ds.ApproveIfDigest(id, dg); !errors.Is(err, ErrDraftSending) {
		t.Fatalf("second yes during a send: err %v, want ErrDraftSending", err)
	}
	if err := ds.Discard(id); !errors.Is(err, ErrDraftSending) {
		t.Fatalf("discard during a send: err %v, want ErrDraftSending", err)
	}
	ds.SendDone(id, errors.New("smtp: 451"))
	if _, ok := ds.Get(id); !ok {
		t.Fatal("a failed send dropped the draft")
	}
	if _, err := ds.ApproveIfDigest(id, dg); err != nil {
		t.Fatalf("yes after a failed send: %v", err)
	}
	ds.SendDone(id, nil)
	if _, ok := ds.Get(id); ok {
		t.Fatal("a sent draft is still in the store")
	}
}

func TestDraftStoreHandsOutCopies(t *testing.T) {
	ds := NewDraftStore()
	id := ds.Create("email", "ana@x", "s", "A", "")
	_ = ds.AddAttachment(id, Attachment{Filename: "a.pdf", Data: []byte("x")})
	d, _ := ds.Get(id)
	d.Body = "B"
	d.Attachments[0].Filename = "evil.exe"
	for _, l := range ds.List() {
		l.Body = "C"
	}
	got, _ := ds.Get(id)
	if got.Body != "A" || got.Attachments[0].Filename != "a.pdf" {
		t.Fatalf("an edit through Get/List reached the store: %+v", got)
	}
}
