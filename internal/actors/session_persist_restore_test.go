// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/agentic"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/provider"
)

// session-persist RC-1 (rr-order-193, 2026-11-12): a pane whose stored state
// could not be READ at restore — a timeout or a busy server, not a missing key
// — came back with no given-name, no meta and so no claude, and its next write
// replaced the good stored record with that blank one. 15 panes of the
// founder's session lost their names that way on the v0.2.18 reload.

// flakyPaneKV fails every Get with a transport-style error while down is set.
// Writes always land, which is exactly the dangerous combination: a store that
// is slow to answer reads but accepts the blank pane's overwrite.
type flakyPaneKV struct {
	*paneMetaMemKV
	down bool
	gets int
}

var errFlakyTimeout = errors.New("nats: timeout")

func (f *flakyPaneKV) Get(key string) (nats.KeyValueEntry, error) {
	f.gets++
	if f.down {
		return nil, errFlakyTimeout
	}
	return f.paneMetaMemKV.Get(key)
}

func restoreTestGroup(kv nats.KeyValue) *PaneGroupActor {
	setup := &agentic.Setup{Provider: provider.NewAgenticProvider(config.Config{})}
	return NewPaneGroupActor("grp-sp", "tab-sp", "lane-sp", "", "", config.Config{}, nil, nil, setup, kv, nil)
}

// storedPane writes what a healthy session leaves behind for one pane: the big
// snapshot and the durable-meta sidecar, both carrying the name and the stamp.
func storedPane(t *testing.T, kv *paneMetaMemKV, id, name string, meta map[string]string) {
	t.Helper()
	snap, err := json.Marshal(domain.PaneSnapshot{ID: id, Title: "classic-octopus", GivenName: name, Meta: meta})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = kv.Put(id, snap)
	side, err := json.Marshal(paneMetaKV{GivenName: name, Meta: meta})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = kv.Put(id+paneMetaKVSuffix, side)
}

func storedSidecar(t *testing.T, kv *paneMetaMemKV, id string) paneMetaKV {
	t.Helper()
	var mk paneMetaKV
	if err := json.Unmarshal(kv.data[id+paneMetaKVSuffix], &mk); err != nil {
		t.Fatalf("sidecar for %s unreadable: %v", id, err)
	}
	return mk
}

func storedSnapshot(t *testing.T, kv *paneMetaMemKV, id string) domain.PaneSnapshot {
	t.Helper()
	var s domain.PaneSnapshot
	if err := json.Unmarshal(kv.data[id], &s); err != nil {
		t.Fatalf("snapshot for %s unreadable: %v", id, err)
	}
	return s
}

// TestRestoreReadErrorNeverOverwritesStoredState is the 11-12 loss: the store
// does not answer the restoring pane's reads, the pane comes up blank, and then
// writes. What is stored must survive that — a read error is not "nothing was
// stored".
func TestRestoreReadErrorNeverOverwritesStoredState(t *testing.T) {
	mem := newPaneMetaMemKV()
	const id = "37799178-0b05-480b-b579-cce356c50ed7"
	meta := map[string]string{
		"agent.native":      "1",
		"agent.kind":        "claude",
		"claude.session_id": "32582660-0000-4000-8000-000000000000",
	}
	storedPane(t, mem, id, "rysh-roadmap", meta)
	kv := &flakyPaneKV{paneMetaMemKV: mem, down: true}

	pa := restoreTestGroup(kv).newRestoredPane(id, "classic-octopus", "")

	// What a live pane does next: any meta or name change writes the sidecar,
	// and the debounced snapshot flush writes the big record.
	pa.setMeta("rysh.note", "after-restart")
	pa.persistDurableMeta()
	pa.flushKV()

	side := storedSidecar(t, mem, id)
	if side.GivenName != "rysh-roadmap" {
		t.Errorf("stored given-name = %q after a restore that could not read it — the blank pane overwrote it", side.GivenName)
	}
	if side.Meta["claude.session_id"] != meta["claude.session_id"] || side.Meta["agent.native"] != "1" {
		t.Errorf("stored meta = %v — the agent stamp the resume sweep needs was overwritten", side.Meta)
	}
	if snap := storedSnapshot(t, mem, id); snap.GivenName != "rysh-roadmap" {
		t.Errorf("stored snapshot given-name = %q — the big record was overwritten too", snap.GivenName)
	}
}

// TestRestoreRetriesATransientReadError: a store that misses one answer and
// then recovers must still restore the pane whole at boot.
func TestRestoreRetriesATransientReadError(t *testing.T) {
	mem := newPaneMetaMemKV()
	const id = "58df9d1f-4e62-423e-b4f7-119ebc4f3b7d"
	storedPane(t, mem, id, "sales-roadmap", map[string]string{"agent.native": "1", "claude.session_id": "147ecfe1-0000-4000-8000-000000000000"})
	kv := &onceFlakyKV{paneMetaMemKV: mem, failLeft: 2}

	pa := restoreTestGroup(kv).newRestoredPane(id, "tender-marmot", "")

	if pa.givenName != "sales-roadmap" {
		t.Errorf("given-name = %q, want sales-roadmap: one missed read must not cost the pane its name", pa.givenName)
	}
	if pa.meta["claude.session_id"] != "147ecfe1-0000-4000-8000-000000000000" {
		t.Errorf("meta = %v: one missed read must not cost the pane its claude", pa.meta)
	}
}

// onceFlakyKV fails the first failLeft Gets, then answers normally.
type onceFlakyKV struct {
	*paneMetaMemKV
	failLeft int
}

func (o *onceFlakyKV) Get(key string) (nats.KeyValueEntry, error) {
	if o.failLeft > 0 {
		o.failLeft--
		return nil, errFlakyTimeout
	}
	return o.paneMetaMemKV.Get(key)
}

// TestRestoreMissingKeysStayAbsence pins the other side: a pane with nothing
// stored (a brand-new pane id, or keys deleted on purpose) restores blank and
// persists normally — "not found" is still absence.
func TestRestoreMissingKeysStayAbsence(t *testing.T) {
	mem := newPaneMetaMemKV()
	const id = "pane-new"
	pa := restoreTestGroup(mem).newRestoredPane(id, "fresh-pane", "")
	pa.givenName = "named-later"
	pa.persistDurableMeta()
	if got := storedSidecar(t, mem, id).GivenName; got != "named-later" {
		t.Errorf("a pane with nothing stored must persist normally; sidecar given-name = %q", got)
	}
}

// TestReloadMergesStoredIdentityUnderEdits: once the store answers, the
// background reload brings the stored name and agent stamp back, keeps an edit
// made while they were unread, and persists the merge — after which the pane
// is an ordinary pane again.
func TestReloadMergesStoredIdentityUnderEdits(t *testing.T) {
	mem := newPaneMetaMemKV()
	const id = "875413c0-ffee-4249-932b-b2f31b13986a"
	storedPane(t, mem, id, "heymates-sprinter", map[string]string{
		"agent.native":      "1",
		"claude.session_id": "2a68d2fb-0000-4000-8000-000000000000",
		"old.key":           "stale",
	})
	kv := &flakyPaneKV{paneMetaMemKV: mem, down: true}
	pa := restoreTestGroup(kv).newRestoredPane(id, "sought-humpback", "")
	if !pa.metaUnread.Load() || !pa.snapUnread.Load() {
		t.Fatalf("a pane whose reads failed must be marked unread (meta=%v snap=%v)", pa.metaUnread.Load(), pa.snapUnread.Load())
	}

	pa.setMeta("rysh.note", "set-while-unread")
	pa.setMeta("old.key", "") // a delete made while unread must stick

	if pa.reloadDurable() {
		t.Fatal("reloadDurable reported success while the store is still down")
	}
	kv.down = false
	if !pa.reloadDurable() {
		t.Fatal("reloadDurable did not finish once the store answered")
	}

	if pa.givenName != "heymates-sprinter" {
		t.Errorf("given-name after reload = %q, want heymates-sprinter", pa.givenName)
	}
	if pa.meta["claude.session_id"] != "2a68d2fb-0000-4000-8000-000000000000" || pa.meta["agent.native"] != "1" {
		t.Errorf("meta after reload = %v: the agent stamp must come back", pa.meta)
	}
	if pa.meta["rysh.note"] != "set-while-unread" {
		t.Errorf("an edit made while unread was lost: %v", pa.meta)
	}
	if _, ok := pa.meta["old.key"]; ok {
		t.Errorf("a delete made while unread was undone by the reload: %v", pa.meta)
	}
	side := storedSidecar(t, mem, id)
	if side.GivenName != "heymates-sprinter" || side.Meta["rysh.note"] != "set-while-unread" {
		t.Errorf("the merge was not persisted: %+v", side)
	}
	if pa.metaUnread.Load() || pa.snapUnread.Load() {
		t.Error("the pane is still marked unread after a successful reload")
	}
}

// TestUnreadSnapshotAloneKeepsIdentityAndRecord: the sidecar read worked but
// the big snapshot did not. The name and stamp are restored at once (they are
// in the sidecar), and the stored snapshot — the scrollback, the histories —
// is kept until it can be read and merged.
func TestUnreadSnapshotAloneKeepsIdentityAndRecord(t *testing.T) {
	mem := newPaneMetaMemKV()
	const id = "f295b64a-11d2-4fbb-8066-b672b209690b"
	storedPane(t, mem, id, "release", map[string]string{"agent.native": "1"})
	snapOnly := &snapFlakyKV{paneMetaMemKV: mem, failKey: id}
	pa := restoreTestGroup(snapOnly).newRestoredPane(id, "advanced-shark", "")

	if pa.givenName != "release" || pa.metaUnread.Load() {
		t.Fatalf("sidecar was readable: name=%q metaUnread=%v", pa.givenName, pa.metaUnread.Load())
	}
	if !pa.snapUnread.Load() {
		t.Fatal("the big snapshot read failed; the pane must be marked snapshot-unread")
	}
	pa.flushKV()
	if snap := storedSnapshot(t, mem, id); snap.Title != "classic-octopus" {
		t.Errorf("the stored snapshot was overwritten while unread (title %q)", snap.Title)
	}
}

// snapFlakyKV fails Gets of exactly one key.
type snapFlakyKV struct {
	*paneMetaMemKV
	failKey string
}

func (s *snapFlakyKV) Get(key string) (nats.KeyValueEntry, error) {
	if key == s.failKey {
		return nil, errFlakyTimeout
	}
	return s.paneMetaMemKV.Get(key)
}
