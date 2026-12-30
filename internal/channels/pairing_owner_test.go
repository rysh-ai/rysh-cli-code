// SPDX-License-Identifier: Apache-2.0

package channels

// Design 155 section 3a, OWNER-SYNC (ac7f9513 13248): a changed owner leaves
// the pairing store, and a reset that did not reach it is an error.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nats-io/nats.go"
)

func ownerStores(t *testing.T, run func(t *testing.T, s *PairingStore)) {
	t.Run("file", func(t *testing.T) { run(t, fileStore(t)) })
	t.Run("kv", func(t *testing.T) {
		t.Chdir(t.TempDir())
		s := NewPairingStore(startJetStreamNATS(t))
		if s.kv == nil {
			t.Fatal("no KV")
		}
		run(t, s)
	})
}

func mustOwner(t *testing.T, s *PairingStore, owner string) {
	t.Helper()
	if err := s.SyncOwner("assistant", "slack", owner); err != nil {
		t.Fatalf("SyncOwner(%s): %v", owner, err)
	}
}

func TestSyncOwnerReplacesTheOldOwner(t *testing.T) {
	ownerStores(t, func(t *testing.T, s *PairingStore) {
		mustOwner(t, s, "UOLD")
		if err := s.Allow("assistant", "slack", "UFRIEND"); err != nil {
			t.Fatal(err)
		}
		req, err := s.AddPending("assistant", "slack", pendingInbound("UWAIT", "w", "hi"))
		if err != nil {
			t.Fatal(err)
		}
		link := json.RawMessage(`{"k":1}`)
		if err := s.SaveDeviceLink("assistant", "slack", link); err != nil {
			t.Fatal(err)
		}

		mustOwner(t, s, "UNEW")
		if !s.Allowed("assistant", "slack", "UNEW") {
			t.Error("the new owner is refused")
		}
		for _, id := range []string{"UOLD", "UFRIEND"} {
			if s.Allowed("assistant", "slack", id) {
				t.Errorf("%s is still allowed", id)
			}
		}
		if _, ok, _ := s.Approve("assistant", "slack", req.Code); ok {
			t.Error("a request held under the old owner could still be approved")
		}
		if got, ok := s.LoadDeviceLink("assistant", "slack"); !ok || string(got) != string(link) {
			t.Error("the device link changed")
		}
	})
}

func TestSyncOwnerSameOwnerKeepsApprovedContacts(t *testing.T) {
	ownerStores(t, func(t *testing.T, s *PairingStore) {
		mustOwner(t, s, "UOWN")
		if err := s.Allow("assistant", "slack", "UFRIEND"); err != nil {
			t.Fatal(err)
		}
		mustOwner(t, s, "UOWN")
		if !s.Allowed("assistant", "slack", "UFRIEND") || !s.Allowed("assistant", "slack", "UOWN") {
			t.Error("the same owner again dropped an approved contact")
		}
	})
}

// A record from before seeded_owner says nothing about who was let in, so the
// first sync resets it even when it already holds the owner.
func TestSyncOwnerResetsARecordWithoutASeededOwner(t *testing.T) {
	ownerStores(t, func(t *testing.T, s *PairingStore) {
		for _, id := range []string{"UOLD", "UNEW"} {
			if err := s.Allow("assistant", "slack", id); err != nil {
				t.Fatal(err)
			}
		}
		mustOwner(t, s, "UNEW")
		if s.Allowed("assistant", "slack", "UOLD") || !s.Allowed("assistant", "slack", "UNEW") {
			t.Error("an unmarked record was trusted")
		}
	})
}

func TestSyncOwnerRemovesTheStaleFallbackFile(t *testing.T) {
	t.Chdir(t.TempDir())
	s := NewPairingStore(startJetStreamNATS(t))
	mustOwner(t, s, "UNEW")
	stale, _ := json.Marshal(PairingRecord{Allowlist: []string{"UOLD"}})
	if err := savePairingFile("assistant", "slack", stale); err != nil {
		t.Fatal(err)
	}
	mustOwner(t, s, "UNEW") // the same owner: the file goes all the same
	s.kv = &faultyKV{KeyValue: s.kv, getErr: errors.New("kv down")}
	if s.Allowed("assistant", "slack", "UOLD") {
		t.Error("the fallback file admits the old owner when the KV is down")
	}
}

// faultyKV fails a read or a write, or drops a write silently.
type faultyKV struct {
	nats.KeyValue
	getErr, putErr error
	dropPut        bool
}

func (f *faultyKV) Get(key string) (nats.KeyValueEntry, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	return f.KeyValue.Get(key)
}

func (f *faultyKV) Put(key string, v []byte) (uint64, error) {
	if f.putErr != nil {
		return 0, f.putErr
	}
	if f.dropPut {
		return 1, nil
	}
	return f.KeyValue.Put(key, v)
}

func TestSyncOwnerFailsWhenTheResetDidNotLand(t *testing.T) {
	down := errors.New("kv down")
	for name, fault := range map[string]faultyKV{
		"read fails":    {getErr: down},
		"write fails":   {putErr: down},
		"write is lost": {dropPut: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			s := NewPairingStore(startJetStreamNATS(t))
			mustOwner(t, s, "UOLD")
			f := fault
			f.KeyValue = s.kv
			s.kv = &f
			if err := s.SyncOwner("assistant", "slack", "UNEW"); err == nil {
				t.Error("no error, and the KV still holds the old owner")
			}
		})
	}
	t.Run("file cannot be written", func(t *testing.T) {
		s := fileStore(t)
		if err := os.MkdirAll(filepath.Join(".rysh", "channel-state"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(".rysh", "channel-state", pairingStateChannel), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := s.SyncOwner("assistant", "slack", "UNEW"); err == nil {
			t.Error("no error")
		}
	})
	t.Run("no owner", func(t *testing.T) {
		if err := fileStore(t).SyncOwner("assistant", "slack", " "); err == nil {
			t.Error("no error")
		}
	})
}
