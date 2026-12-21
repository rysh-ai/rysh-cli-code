// SPDX-License-Identifier: Apache-2.0

package channels

import (
	"os"
	"path/filepath"
	"testing"
)

// The store is shared by ALL of a humanoid's channels, and ApproveLatest is
// what the owner's bare "send" resolves to. Since the channel send tools now
// verify approval IN CODE for slack, email and whatsapp alike, a
// channel-blind ApproveLatest would let a "send" aimed at one channel
// authorise a pending draft on another — these tests pin the channel scoping.

func TestApproveLatestIsChannelScoped(t *testing.T) {
	ds := NewDraftStore()
	emailID := ds.Create("email", "a@example.com", "hi", "email body", "")
	slackID := ds.Create("slack", "C123", "", "slack body", "")

	// A whatsapp-scoped "send" with no whatsapp drafts approves nothing.
	if id, ok := ds.ApproveLatest("whatsapp"); ok {
		t.Fatalf("no whatsapp draft exists, but %q was approved", id)
	}

	// An email-scoped "send" must approve the email draft even though the
	// slack draft is newer.
	id, ok := ds.ApproveLatest("email")
	if !ok || id != emailID {
		t.Fatalf("ApproveLatest(email) = %q, %v; want %q", id, ok, emailID)
	}
	if d, _ := ds.Get(slackID); d.Approved() {
		t.Fatal("the slack draft must remain pending — it was never confirmed")
	}
}

func TestApproveLatestEmptyChannelMatchesAny(t *testing.T) {
	ds := NewDraftStore()
	id := ds.Create("email", "a@example.com", "hi", "body", "")

	got, ok := ds.ApproveLatest("")
	if !ok || got != id {
		t.Fatalf("ApproveLatest(\"\") = %q, %v; want %q", got, ok, id)
	}
}

// TestApproveLatestOnlyConsidersPending re-pins the existing exactly-once
// property under the new signature: a repeated "send" cannot re-approve a
// draft that is already approved (or resurrect a sent-and-deleted one).
func TestApproveLatestOnlyConsidersPending(t *testing.T) {
	ds := NewDraftStore()
	ds.Create("slack", "C123", "", "body", "")

	if _, ok := ds.ApproveLatest("slack"); !ok {
		t.Fatal("first send should approve the pending draft")
	}
	if id, ok := ds.ApproveLatest("slack"); ok {
		t.Fatalf("second send must find nothing pending, approved %q", id)
	}
}

func TestApproveLatestNilStoreIsSafe(t *testing.T) {
	var ds *DraftStore
	if _, ok := ds.ApproveLatest("email"); ok {
		t.Fatal("a nil store can approve nothing")
	}
}

// EM-CONV a: a draft survives a restart, and its approval never does — after
// a restart every draft waits for a fresh owner yes.
func TestDraftSurvivesRestart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "drafts")
	ds, err := NewFileDraftStore(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	id := ds.Create("email", "customer@example.test", "Re: invoice", "Thanks, attached.", "<m1@example.test>")
	if err := ds.Update(id, "Thanks, the invoice is attached."); err != nil {
		t.Fatalf("update: %v", err)
	}
	ds2, err := NewFileDraftStore(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	d, ok := ds2.Get(id)
	if !ok {
		t.Fatalf("draft %s lost on restart", id)
	}
	if d.To != "customer@example.test" || d.Subject != "Re: invoice" || d.Body != "Thanks, the invoice is attached." ||
		d.InReplyTo != "<m1@example.test>" || d.Channel != "email" {
		t.Errorf("reopened draft = %+v", d)
	}
	// Ids are never reused, so a stale "send <id>" cannot reach a new draft.
	if id2 := ds2.Create("email", "x@example.test", "s", "b", ""); id2 == id {
		t.Errorf("new draft reused id %s", id)
	}
	// A deleted draft stays deleted.
	ds2.Delete(id)
	ds3, _ := NewFileDraftStore(dir)
	if _, ok := ds3.Get(id); ok {
		t.Errorf("deleted draft %s came back", id)
	}
	// Customer mail on disk is the owner's only (risk row: privacy).
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %v (%v), want 0700", fi, err)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) == 0 {
		t.Fatalf("no file in %s", dir)
	}
	for _, e := range ents {
		if fi, err := e.Info(); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %v, want 0600", e.Name(), fi.Mode().Perm())
		}
	}
}

func TestUnapprovedDraftNeverSentAfterRestart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "drafts")
	ds, err := NewFileDraftStore(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	pending := ds.Create("email", "a@example.test", "s", "pending", "")
	approved := ds.Create("email", "b@example.test", "s", "approved before the restart", "")
	if !ds.Approve(approved) {
		t.Fatalf("approve %s", approved)
	}
	ds2, err := NewFileDraftStore(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	for _, id := range []string{pending, approved} {
		d, ok := ds2.Get(id)
		if !ok {
			t.Fatalf("draft %s lost on restart", id)
		}
		if d.Approved() {
			t.Errorf("draft %s is approved after a restart; a send needs a fresh yes", id)
		}
	}
	// A fresh yes after the restart still works, and persists nothing.
	if !ds2.Approve(pending) {
		t.Fatalf("approve after restart")
	}
	ds3, _ := NewFileDraftStore(dir)
	if d, _ := ds3.Get(pending); d == nil || d.Approved() {
		t.Errorf("approval written to disk: %+v", d)
	}
}
