// SPDX-License-Identifier: Apache-2.0

package timeline

import "testing"

// The daemon's own events: per pane, newest kept, ids unique, a forgotten
// pane gone, and Merge orders two feeds by time (claude's first on a tie).
func TestRecorder(t *testing.T) {
	r := NewRecorder(3)
	for i, d := range []string{"on", "off", "on", "off"} {
		r.Add("p1", Event{At: int64(10 + i), Kind: KindAttention, Decision: d})
	}
	r.Add("p2", Event{Kind: KindApproval, Decision: "pending"})
	got := r.Events("p1")
	if len(got) != 3 || got[0].At != 11 || got[2].At != 13 {
		t.Fatalf("p1 = %+v", got)
	}
	ids := map[string]bool{}
	for _, e := range append(got, r.Events("p2")...) {
		if e.ID == "" || ids[e.ID] || e.Source != SourceRysh || e.Agent != AgentMain {
			t.Errorf("event %+v: id empty/repeated or source/agent wrong", e)
		}
		ids[e.ID] = true
	}
	if p2 := r.Events("p2"); len(p2) != 1 || p2[0].At == 0 {
		t.Errorf("p2 = %+v (At must default to now)", p2)
	}
	got[0].Decision = "changed"
	if r.Events("p1")[0].Decision == "changed" {
		t.Error("Events returned the recorder's own slice")
	}
	r.Forget("p1")
	if len(r.Events("p1")) != 0 {
		t.Error("a forgotten pane still has events")
	}
	var nilRec *Recorder
	nilRec.Add("p", Event{})
	if nilRec.Events("p") != nil {
		t.Error("a nil recorder must be inert")
	}
}

func TestMerge(t *testing.T) {
	a := []Event{{ID: "a1", At: 1}, {ID: "a2", At: 5}}
	b := []Event{{ID: "b1", At: 0}, {ID: "b2", At: 5}, {ID: "b3", At: 9}}
	got := Merge(a, b)
	want := []string{"b1", "a1", "a2", "b2", "b3"}
	if len(got) != len(want) {
		t.Fatalf("merge = %+v", got)
	}
	for i, w := range want {
		if got[i].ID != w {
			t.Fatalf("merge order = %+v, want %v", got, want)
		}
	}
}
