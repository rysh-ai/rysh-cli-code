// SPDX-License-Identifier: Apache-2.0

package review

import (
	"strings"
	"testing"
)

func TestRecordsNewestFirstCappedAndPerRepo(t *testing.T) {
	rs := NewRecords(newMemKV())
	for i := 0; i < MaxMergeRecords+5; i++ {
		if _, err := rs.Add(MergeRecord{Repo: "acme/widgets", PR: i, Result: "refused"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := rs.Add(MergeRecord{Repo: "acme/other", PR: 1, Result: "merged"}); err != nil {
		t.Fatal(err)
	}
	got, err := rs.List("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != MaxMergeRecords || got[0].PR != MaxMergeRecords+4 || got[0].ID == "" || got[0].At == 0 {
		t.Fatalf("len %d first %+v", len(got), got[0])
	}
	if other, _ := rs.List("acme/other"); len(other) != 1 {
		t.Fatalf("other repo = %d records", len(other))
	}
	if none, err := rs.List("acme/none"); err != nil || len(none) != 0 {
		t.Fatalf("empty repo: %v %v", none, err)
	}
}

func TestRecordKeysDoNotCollide(t *testing.T) {
	seen := map[string]string{}
	for _, repo := range []string{"a.b/c", "a/b.c", "a_d/c", "a._/c", "a/b_c", "a/b__c"} {
		k, err := recordKey(repo)
		if err != nil {
			t.Fatal(err)
		}
		if prev, ok := seen[k]; ok {
			t.Fatalf("%s and %s share key %s", prev, repo, k)
		}
		seen[k] = repo
	}
	for _, bad := range []string{"", "acme", "a/b/c", "a b/c", "../x/y"} {
		if _, err := recordKey(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestRecordErrorIsOneShortLine(t *testing.T) {
	rs := NewRecords(newMemKV())
	r, err := rs.Add(MergeRecord{Repo: "acme/widgets", Result: "error", Error: "line one\nline two " + strings.Repeat("x", 300)})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.Error, "\n") || len(r.Error) > 100 {
		t.Fatalf("error = %q", r.Error)
	}
}

func TestLastPolicyHash(t *testing.T) {
	rs := NewRecords(newMemKV())
	if h, err := rs.LastPolicyHash("acme/widgets"); err != nil || h != "" {
		t.Fatalf("none: %q %v", h, err)
	}
	_, _ = rs.Add(MergeRecord{Repo: "acme/widgets", Policy: RecordPolicy{Source: "project", Hash: "h1"}})
	_, _ = rs.Add(MergeRecord{Repo: "acme/widgets", Policy: RecordPolicy{Source: "project", Hash: "h2"}})
	if h, _ := rs.LastPolicyHash("acme/widgets"); h != "h2" {
		t.Fatalf("last = %q", h)
	}
}
