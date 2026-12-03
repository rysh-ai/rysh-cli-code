// SPDX-License-Identifier: Apache-2.0

package review

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
)

// SC-C2 approval records (design §7): one for every merge_approve, refused and
// failed ones too, keyed by repository so a record outlives its pane. A record
// is what happened and who asked through which door; it is not an
// authentication (security-lead ledger 438).

// MaxMergeRecords is how many records a repository keeps (newest).
const MaxMergeRecords = 200

// RecordBy is who asked: the door (app), the pane under review, a name.
type RecordBy struct {
	Door string `json:"door"`
	Pane string `json:"pane"`
	Name string `json:"name"`
}

// RecordPolicy is the policy the gate read.
type RecordPolicy struct {
	Source string `json:"source"`
	Hash   string `json:"hash"`
}

// MergeRecord is one merge decision.
type MergeRecord struct {
	ID            string        `json:"id"`
	Repo          string        `json:"repo"`
	PR            int           `json:"pr"`
	HeadSHA       string        `json:"head_sha"`
	Method        string        `json:"method"`
	At            int64         `json:"at"`
	By            RecordBy      `json:"by"`
	Gate          Gate          `json:"gate"`
	ChecksSummary ChecksSummary `json:"checks_summary"`
	TodosOpen     int           `json:"todos_open"`
	Policy        RecordPolicy  `json:"policy"`
	Result        string        `json:"result"` // merged | refused | error
	MergeSHA      string        `json:"merge_sha,omitempty"`
	Error         string        `json:"error,omitempty"`
}

// Records stores merge records in the review KV.
type Records struct {
	mu sync.Mutex
	kv nats.KeyValue
}

// NewRecords is the record store over kv (the review store's bucket).
func NewRecords(kv nats.KeyValue) *Records { return &Records{kv: kv} }

// recordKey is the KV key for owner/name. Both parts are [A-Za-z0-9._-]
// (PRTarget); '.' is the KV separator, so it is escaped.
func recordKey(repo string) (string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || !slugPart.MatchString(owner) || !slugPart.MatchString(name) {
		return "", fmt.Errorf("review: bad repository %q", repo)
	}
	esc := func(s string) string { return strings.ReplaceAll(strings.ReplaceAll(s, "_", "__"), ".", "_d") }
	return "merges." + esc(owner) + "." + esc(name), nil
}

// List is repo's records, newest first.
func (s *Records) List(repo string) ([]MergeRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load(repo)
}

func (s *Records) load(repo string) ([]MergeRecord, error) {
	if s == nil || s.kv == nil {
		return nil, errors.New("review: no record store")
	}
	key, err := recordKey(repo)
	if err != nil {
		return nil, err
	}
	e, err := s.kv.Get(key)
	if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
		return []MergeRecord{}, nil
	}
	if err != nil {
		return nil, err
	}
	var rs []MergeRecord
	if err := json.Unmarshal(e.Value(), &rs); err != nil {
		return nil, fmt.Errorf("review: stored merge records unreadable: %w", err)
	}
	return rs, nil
}

// Add stores r first (newest), with a new id and time, and keeps the newest
// MaxMergeRecords.
func (s *Records) Add(r MergeRecord) (MergeRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rs, err := s.load(r.Repo)
	if err != nil {
		return MergeRecord{}, err
	}
	r.ID, r.At = uuid.NewString(), nowMS()
	r.Error = safeWord(r.Error)
	rs = append([]MergeRecord{r}, rs...)
	if len(rs) > MaxMergeRecords {
		rs = rs[:MaxMergeRecords]
	}
	data, err := json.Marshal(rs)
	if err != nil {
		return MergeRecord{}, err
	}
	key, _ := recordKey(r.Repo)
	if _, err := s.kv.Put(key, data); err != nil {
		return MergeRecord{}, err
	}
	return r, nil
}

// LastPolicyHash is the policy hash of repo's newest record, "" with none
// (security-lead G3-4: the panel shows a policy change before approve).
func (s *Records) LastPolicyHash(repo string) (string, error) {
	rs, err := s.List(repo)
	if err != nil || len(rs) == 0 {
		return "", err
	}
	return rs[0].Policy.Hash, nil
}
