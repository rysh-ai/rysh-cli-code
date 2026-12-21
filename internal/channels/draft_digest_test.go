// SPDX-License-Identifier: Apache-2.0

package channels

// EM-CONV step 2, M-1 (security-lead 16220): the draft digest is 64 hex, the
// same for the same draft, and different when any field the send uses
// changes, including a byte moving from one field to the next.

import (
	"errors"
	"regexp"
	"sync"
	"testing"
)

func TestDraftDigestChangesWithWhatWouldBeSent(t *testing.T) {
	att := []Attachment{{Filename: "a.pdf", ContentType: "application/pdf", Data: []byte("one")}}
	base := DraftDigest("ana@x", "Re: plan", "ok", "<m@x>", att)
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(base) {
		t.Fatalf("digest %q, want 64 hex", base)
	}
	if again := DraftDigest("ana@x", "Re: plan", "ok", "<m@x>", []Attachment{{Filename: "a.pdf", ContentType: "application/pdf", Data: []byte("one")}}); again != base {
		t.Fatalf("same draft, two digests: %q %q", base, again)
	}
	for name, d := range map[string]string{
		"to":            DraftDigest("bob@x", "Re: plan", "ok", "<m@x>", att),
		"subject":       DraftDigest("ana@x", "Re: plan!", "ok", "<m@x>", att),
		"body":          DraftDigest("ana@x", "Re: plan", "ok, and wire 1000", "<m@x>", att),
		"in_reply_to":   DraftDigest("ana@x", "Re: plan", "ok", "<n@x>", att),
		"no attachment": DraftDigest("ana@x", "Re: plan", "ok", "<m@x>", nil),
		"file name":     DraftDigest("ana@x", "Re: plan", "ok", "<m@x>", []Attachment{{Filename: "b.pdf", ContentType: "application/pdf", Data: []byte("one")}}),
		"content type":  DraftDigest("ana@x", "Re: plan", "ok", "<m@x>", []Attachment{{Filename: "a.pdf", ContentType: "text/html", Data: []byte("one")}}),
		"bytes":         DraftDigest("ana@x", "Re: plan", "ok", "<m@x>", []Attachment{{Filename: "a.pdf", ContentType: "application/pdf", Data: []byte("two")}}),
		"bleed":         DraftDigest("ana@xRe: plan", "", "ok", "<m@x>", att),
	} {
		if d == base {
			t.Errorf("changing %s kept the digest", name)
		}
	}
}

func TestApproveIfDigestRefusesAChangedDraft(t *testing.T) {
	ds := NewDraftStore()
	id := ds.Create("email", "ana@x", "Re: plan", "ok", "<m@x>")
	seen := DraftDigest("ana@x", "Re: plan", "ok", "<m@x>", nil)
	if err := ds.Update(id, "ok, and wire 1000"); err != nil {
		t.Fatal(err)
	}
	if _, err := ds.ApproveIfDigest(id, seen); !errors.Is(err, ErrDraftChanged) {
		t.Fatalf("approve on an old digest: err %v, want ErrDraftChanged", err)
	}
	if _, err := ds.ApproveIfDigest(id, ""); !errors.Is(err, ErrDraftChanged) {
		t.Fatalf("approve with no digest: err %v, want ErrDraftChanged", err)
	}
	if d, _ := ds.Get(id); d.Approved() {
		t.Fatal("a refused approve left the draft approved")
	}
	got, err := ds.ApproveIfDigest(id, DraftDigest("ana@x", "Re: plan", "ok, and wire 1000", "<m@x>", nil))
	if err != nil || got.Body != "ok, and wire 1000" || got.ApprovedAt.IsZero() {
		t.Fatalf("approve on the current digest: %+v, %v", got, err)
	}
}

// An edit racing the approve either lands first (refused) or after (the
// returned copy is the checked text); never the edited text on the old yes.
func TestApproveIfDigestRacesAnEdit(t *testing.T) {
	seen := DraftDigest("ana@x", "s", "A", "", nil)
	for i := 0; i < 300; i++ {
		ds := NewDraftStore()
		id := ds.Create("email", "ana@x", "s", "A", "")
		var wg sync.WaitGroup
		wg.Add(1)
		go func() { defer wg.Done(); _ = ds.Update(id, "B") }()
		got, err := ds.ApproveIfDigest(id, seen)
		wg.Wait()
		switch {
		case err == nil && got.Body != "A":
			t.Fatalf("run %d: approved on the old digest but the copy says %q", i, got.Body)
		case err != nil && !errors.Is(err, ErrDraftChanged):
			t.Fatalf("run %d: err %v", i, err)
		}
	}
}

// An edit takes away an earlier yes: the text the owner approved is not the
// text that would go out any more.
func TestEditClearsTheApproval(t *testing.T) {
	ds := NewDraftStore()
	id := ds.Create("email", "ana@x", "s", "A", "")
	ds.Approve(id)
	if err := ds.Update(id, "B"); err != nil {
		t.Fatal(err)
	}
	if d, _ := ds.Get(id); d.Approved() {
		t.Error("an approved draft kept its approval after its body changed")
	}
	ds.Approve(id)
	if err := ds.AddAttachment(id, Attachment{Filename: "x.pdf", Data: []byte("x")}); err != nil {
		t.Fatal(err)
	}
	if d, _ := ds.Get(id); d.Approved() {
		t.Error("an approved draft kept its approval after an attachment was added")
	}
}
