// SPDX-License-Identifier: Apache-2.0

package channels

import "testing"

func TestDraftStoreOnCreateSeesEachNewDraft(t *testing.T) {
	ds := NewDraftStore()
	var seen []Draft
	ds.OnCreate = func(d Draft) { seen = append(seen, d) }
	id := ds.Create("slack", "CGENERAL01", "", "Launch at 10:00", "")
	if len(seen) != 1 || seen[0].ID != id || seen[0].Channel != "slack" || seen[0].To != "CGENERAL01" || seen[0].Body != "Launch at 10:00" {
		t.Fatalf("OnCreate saw %+v", seen)
	}
	if seen[0].Approved() {
		t.Error("a new draft is approved")
	}
	ds.Approve(id)
	_ = ds.Update(id, "changed")
	if len(seen) != 1 {
		t.Errorf("OnCreate ran %d times; only Create may call it", len(seen))
	}
}
