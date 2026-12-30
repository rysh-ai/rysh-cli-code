// SPDX-License-Identifier: Apache-2.0

package channels

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/nats-io/nats.go"
)

// SyncOwner makes owner the (humanoid, channel) owner. When the record was
// last reset to somebody else, or never, its allowlist becomes owner alone and
// every pending request goes; the device link stays (design 155 section 3a).
// The same owner again keeps the contacts approved since.
//
// Unlike save it never degrades: a reset that landed only in the fallback file
// would be undone by the next KV read. So a nil return means the store read
// back what was written, and no fallback file says otherwise. On an error the
// caller must not start the channel.
func (s *PairingStore) SyncOwner(humanoid, channel, owner string) error {
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return errors.New("pairing: no owner to sync")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.loadStrict(humanoid, channel)
	if err != nil {
		return err
	}
	if rec.SeededOwner != owner {
		rec.Allowlist = []string{owner}
		rec.Pending = map[string]PendingReq{}
		rec.SeededOwner = owner
		if err := s.saveStrict(humanoid, channel, rec); err != nil {
			return err
		}
	}
	if s.kv == nil {
		return nil // the file is the store
	}
	path := channelStatePath(pairingStateChannel, pairingFileAccount(humanoid, channel))
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("pairing: remove the fallback file: %w", err)
	}
	return nil
}

// loadStrict is load without the fallback: a KV that cannot be read is an
// error. A record that does not parse is an empty one, which SyncOwner resets.
func (s *PairingStore) loadStrict(humanoid, channel string) (PairingRecord, error) {
	var data []byte
	if s.kv != nil {
		entry, err := s.kv.Get(pairingKVKey(humanoid, channel))
		if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
			return PairingRecord{}, fmt.Errorf("pairing: read the store: %w", err)
		}
		if err == nil {
			data = entry.Value()
		}
	} else {
		var err error
		data, err = os.ReadFile(channelStatePath(pairingStateChannel, pairingFileAccount(humanoid, channel)))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return PairingRecord{}, fmt.Errorf("pairing: read the store: %w", err)
		}
	}
	var rec PairingRecord
	if len(data) > 0 && json.Unmarshal(data, &rec) != nil {
		rec = PairingRecord{}
	}
	return ensurePairingMaps(rec), nil
}

// saveStrict writes the record to the one store loadStrict reads and reads it
// back.
func (s *PairingStore) saveStrict(humanoid, channel string, rec PairingRecord) error {
	rec.UpdatedAt = s.now()
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if s.kv == nil {
		if err := savePairingFile(humanoid, channel, data); err != nil {
			return fmt.Errorf("pairing: write the store: %w", err)
		}
		return nil
	}
	key := pairingKVKey(humanoid, channel)
	if _, err := s.kv.Put(key, data); err != nil {
		return fmt.Errorf("pairing: write the store: %w", err)
	}
	entry, err := s.kv.Get(key)
	if err != nil {
		return fmt.Errorf("pairing: read the store back: %w", err)
	}
	if !bytes.Equal(entry.Value(), data) {
		return errors.New("pairing: the store does not hold what was written")
	}
	return nil
}
