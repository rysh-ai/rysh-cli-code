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

// StoreSuffix is the pane-bucket key suffix for a pane's comments
// (key = paneID + StoreSuffix), deleted with the pane.
const StoreSuffix = ".review"

// Store keeps each pane's review comments in the session's pane bucket. One
// per daemon: its mutex is what makes a read-modify-write of a pane's list
// safe between the ## command path and the web panel.
type Store struct {
	kv       nats.KeyValue
	mu       sync.Mutex
	onChange func(paneID string)
}

// NewStore is a store over the session's pane bucket.
func NewStore(kv nats.KeyValue) *Store { return &Store{kv: kv} }

// SetOnChange sets the one listener told that a pane's comments changed (the
// web panel's comments_changed); a later call replaces it, so a restarted web
// server does not leave its predecessor listening. Called outside the lock.
func (s *Store) SetOnChange(f func(paneID string)) {
	s.mu.Lock()
	s.onChange = f
	s.mu.Unlock()
}

// List returns a pane's comments, oldest first.
func (s *Store) List(paneID string) ([]Comment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load(paneID)
}

func (s *Store) load(paneID string) ([]Comment, error) {
	if s.kv == nil {
		return nil, errors.New("review: no store")
	}
	e, err := s.kv.Get(paneID + StoreSuffix)
	if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
		return []Comment{}, nil
	}
	if err != nil {
		return nil, err
	}
	var cs []Comment
	if err := json.Unmarshal(e.Value(), &cs); err != nil {
		return nil, fmt.Errorf("review: stored comments unreadable: %w", err)
	}
	return cs, nil
}

func (s *Store) save(paneID string, cs []Comment) error {
	data, err := json.Marshal(cs)
	if err != nil {
		return err
	}
	_, err = s.kv.Put(paneID+StoreSuffix, data)
	return err
}

// Add stores a new comment: it gets an id, a time and state "open".
func (s *Store) Add(paneID string, c Comment) (Comment, error) {
	c.ID, c.CreatedAt, c.State, c.Outdated = uuid.NewString(), nowMS(), "open", false
	if err := ValidateComment(c); err != nil {
		return Comment{}, err
	}
	s.mu.Lock()
	cs, err := s.load(paneID)
	if err == nil && len(cs) >= MaxComments {
		err = fmt.Errorf("review: %d comments on this pane is the limit", MaxComments)
	}
	if err == nil {
		err = s.save(paneID, append(cs, c))
	}
	s.mu.Unlock()
	if err != nil {
		return Comment{}, err
	}
	s.changed(paneID)
	return c, nil
}

// SetState marks a comment open or resolved. ("sent" is G3b's: a comment
// handed to the agent, which this half never does.)
func (s *Store) SetState(paneID, id, state string) error {
	return s.SetStateBy(paneID, id, state, "")
}

// SetStateBy is SetState recording who changed it (the door and pane the
// daemon saw) and when.
func (s *Store) SetStateBy(paneID, id, state, by string) error {
	if state != "open" && state != "resolved" {
		return fmt.Errorf("review: state must be open or resolved, got %q", state)
	}
	if hasControl(by, false) {
		return errors.New("review: state_by must not hold control characters")
	}
	at := nowMS()
	return s.edit(paneID, id, func(cs []Comment, i int) []Comment {
		cs[i].State, cs[i].StateBy, cs[i].StateAt = state, by, at
		return cs
	})
}

// OpenTodos is the ids of the pane's blocking comments that are not
// resolved (open or sent), in store order: what holds a merge back.
func (s *Store) OpenTodos(paneID string) ([]string, error) {
	cs, err := s.List(paneID)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, c := range cs {
		if c.Blocking && c.State != "resolved" {
			ids = append(ids, c.ID)
		}
	}
	return ids, nil
}

// Delete removes a comment.
func (s *Store) Delete(paneID, id string) error {
	return s.edit(paneID, id, func(cs []Comment, i int) []Comment { return append(cs[:i], cs[i+1:]...) })
}

func (s *Store) edit(paneID, id string, f func([]Comment, int) []Comment) error {
	id = strings.TrimSpace(id)
	s.mu.Lock()
	cs, err := s.load(paneID)
	if err == nil {
		// An exact id wins; else a prefix of 8+ characters that names exactly
		// one comment. An ambiguous prefix edits nothing.
		i, n := -1, 0
		for j := range cs {
			if cs[j].ID == id {
				i, n = j, 1
				break
			}
			if len(id) >= 8 && strings.HasPrefix(cs[j].ID, id) {
				i, n = j, n+1
			}
		}
		if n > 1 {
			err = fmt.Errorf("review: comment id %q is ambiguous on this pane; give more of it", id)
		} else if i < 0 {
			err = fmt.Errorf("review: no comment %q on this pane", id)
		} else {
			err = s.save(paneID, f(cs, i))
		}
	}
	s.mu.Unlock()
	if err == nil {
		s.changed(paneID)
	}
	return err
}

func (s *Store) changed(paneID string) {
	s.mu.Lock()
	f := s.onChange
	s.mu.Unlock()
	if f != nil {
		f(paneID)
	}
}
