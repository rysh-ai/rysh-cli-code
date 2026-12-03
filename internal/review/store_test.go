// SPDX-License-Identifier: Apache-2.0

package review

import (
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
)

// memKV is the slice of nats.KeyValue the store uses, in memory.
type memKV struct {
	nats.KeyValue
	data map[string][]byte
}

func newMemKV() *memKV { return &memKV{data: map[string][]byte{}} }

func (m *memKV) Put(key string, value []byte) (uint64, error) {
	m.data[key] = append([]byte(nil), value...)
	return 1, nil
}

func (m *memKV) Get(key string) (nats.KeyValueEntry, error) {
	v, ok := m.data[key]
	if !ok {
		return nil, nats.ErrKeyNotFound
	}
	return memEntry{value: v}, nil
}

type memEntry struct {
	nats.KeyValueEntry
	value []byte
}

func (e memEntry) Value() []byte { return e.value }

func okComment(body string) Comment {
	return Comment{Path: "a.go", Side: "new", Line: 1, Body: body, Author: Author{Kind: "user", Name: "h"}}
}

func TestStoreAddListAndPaneIsolation(t *testing.T) {
	s := NewStore(newMemKV())
	// Whatever the caller sends, a new comment starts open, current and with
	// the store's own id and time.
	in := okComment("first")
	in.ID, in.State, in.Outdated, in.CreatedAt = "forged", "sent", true, 1
	c, err := s.Add("p1", in)
	if err != nil {
		t.Fatal(err)
	}
	if c.ID == "forged" || c.State != "open" || c.Outdated || c.CreatedAt == 1 {
		t.Errorf("Add kept caller-set fields: %+v", c)
	}
	if _, err := s.Add("p1", okComment("")); err == nil {
		t.Error("an empty comment was stored")
	}
	if cs, _ := s.List("p1"); len(cs) != 1 || cs[0].Body != "first" {
		t.Errorf("p1 comments = %+v, want the one valid comment", cs)
	}
	if cs, err := s.List("p2"); err != nil || len(cs) != 0 {
		t.Errorf("p2 sees %d comment(s), err %v; comments belong to one pane", len(cs), err)
	}
}

func TestStoreCapsCommentsPerPane(t *testing.T) {
	s := NewStore(newMemKV())
	for i := 0; i < MaxComments; i++ {
		if _, err := s.Add("p1", okComment("c")); err != nil {
			t.Fatalf("comment %d: %v", i, err)
		}
	}
	if _, err := s.Add("p1", okComment("one too many")); err == nil {
		t.Errorf("comment %d was stored; the limit is %d", MaxComments+1, MaxComments)
	}
}

func TestStoreEditsByIDOrUnambiguousPrefix(t *testing.T) {
	s := NewStore(newMemKV())
	a, _ := s.Add("p1", okComment("a"))
	b, _ := s.Add("p1", okComment("b"))

	if err := s.SetState("p1", a.ID, "sent"); err == nil {
		t.Error(`state "sent" was accepted; only G3b hands comments to the agent`)
	}
	if err := s.SetState("p1", a.ID[:7], "resolved"); err == nil {
		t.Error("a 7-character id prefix was accepted; the minimum is 8")
	}
	if err := s.SetState("p1", a.ID[:8], "resolved"); err != nil {
		t.Fatalf("resolve by 8-character prefix: %v", err)
	}
	if err := s.SetState("p2", b.ID, "resolved"); err == nil {
		t.Error("p2 resolved a comment that lives on p1")
	}

	// Two ids sharing a prefix: the prefix names neither, so it edits neither.
	cs, _ := s.List("p1")
	cs[1].ID = cs[0].ID[:8] + "-twin"
	if err := s.save("p1", cs); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("p1", a.ID[:8]); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Errorf("an ambiguous prefix deleted a comment (err %v)", err)
	}
	if err := s.Delete("p1", a.ID); err != nil {
		t.Fatalf("delete by full id: %v", err)
	}
	if cs, _ := s.List("p1"); len(cs) != 1 || cs[0].Body != "b" || cs[0].State != "open" {
		t.Errorf("after delete: %+v, want only b, still open", cs)
	}
}

func TestStoreTellsOnlyTheLatestListener(t *testing.T) {
	s := NewStore(newMemKV())
	var old, cur []string
	s.SetOnChange(func(p string) { old = append(old, p) })
	s.SetOnChange(func(p string) { cur = append(cur, p) })
	c, _ := s.Add("p1", okComment("x"))
	_ = s.SetState("p1", c.ID, "resolved")
	_, _ = s.Add("p1", okComment("")) // refused: no event
	if len(old) != 0 {
		t.Errorf("a replaced listener was told %v", old)
	}
	if len(cur) != 2 || cur[0] != "p1" {
		t.Errorf("listener got %v, want [p1 p1]", cur)
	}
}
