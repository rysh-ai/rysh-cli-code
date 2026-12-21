// SPDX-License-Identifier: Apache-2.0

package autoplan

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

// SWARM b (sprint 0.2.30 row D, design 141 §1.4 and §2): the command's words,
// the merger that starts only when every part is done, the scope check the
// merger reports, and the one review it hands to. RED on purpose: names-only
// stubs in swarm.go.

func TestParseSwarmArgs(t *testing.T) {
	got, err := ParseSwarmArgs([]string{"3", "--review", "pane:p7", "ship", "the", "route"})
	if err != nil || got != (SwarmArgs{N: 3, Review: "pane:p7", Goal: "ship the route"}) {
		t.Fatalf("got %+v, %v; want n 3, review pane:p7, goal", got, err)
	}
	if got, err := ParseSwarmArgs([]string{"2", "fix", "it"}); err != nil || got.N != 2 || got.Review != "" || got.Goal != "fix it" {
		t.Fatalf("no review: %+v, %v", got, err)
	}
	for name, a := range map[string][]string{
		"none":        nil,
		"no goal":     {"3"},
		"one":         {"1", "goal"},
		"nine":        {"9", "goal"},
		"not a count": {"x", "goal"},
		"review bare": {"3", "--review"},
		"review only": {"3", "--review", "pane:p7"},
	} {
		if _, err := ParseSwarmArgs(a); err == nil {
			t.Errorf("%s: %q accepted, want refused", name, a)
		}
	}
}

func TestMergerStartsOnlyWhenEveryPartIsDone(t *testing.T) {
	st := map[string]string{"t1": "done", "t2": "claimed", "t3": "done"}
	get := func(id string) string { return st[id] }
	ids := []string{"t1", "t2", "t3"}
	if MergeReady(ids, get) {
		t.Fatal("ready with t2 still claimed")
	}
	st["t2"] = "done"
	if !MergeReady(ids, get) {
		t.Fatal("not ready with every part done")
	}
	if MergeReady(nil, get) {
		t.Fatal("ready with no parts")
	}
	if MergeReady([]string{"t1", "gone"}, get) {
		t.Fatal("ready with a part missing from the board")
	}
}

func TestMergerTaskNamesPartsScopeCheckAndReview(t *testing.T) {
	s, err := SplitGoal(context.Background(), &script{planner: []string{threeParts}}, "goal", 3)
	if err != nil {
		t.Fatal(err)
	}
	title, body := MergerTask(s, []string{"t1", "t2", "t3"}, "pane:p7")
	if title == "" || !strings.Contains(body, s.Merge) {
		t.Fatalf("title %q body %q: want a title and the merge job", title, body)
	}
	for _, want := range []string{"t1", "t2", "t3", "internal/api/", "web/src/api/client.ts", "docs/", "git diff --name-only", "##task handoff", "pane:p7"} {
		if !strings.Contains(body, want) {
			t.Errorf("merger body lacks %q:\n%s", want, body)
		}
	}
	_, body = MergerTask(s, []string{"t1", "t2", "t3"}, "")
	if !strings.Contains(body, "##review diff") || strings.Contains(body, "##task handoff") {
		t.Errorf("no reviewer named: want the review in this pane (##review diff), no handoff:\n%s", body)
	}
}

func TestOutOfScopeFlagsPathsOutsideThePartScope(t *testing.T) {
	scope := []string{"internal/api/", "web/src/api/client.ts"}
	changed := []string{"internal/api/route.go", "internal/apikeys/k.go", "web/src/api/client.ts", "web/src/api/other.ts", "./internal/api/x_test.go", "go.mod"}
	got := OutOfScope(changed, scope)
	want := []string{"go.mod", "internal/apikeys/k.go", "web/src/api/other.ts"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("out of scope = %q, want %q", got, want)
	}
	if got := OutOfScope([]string{"internal/api/a.go"}, scope); len(got) != 0 {
		t.Fatalf("in scope flagged: %q", got)
	}
	if got := OutOfScope([]string{"../etc/x", "/abs/y"}, scope); len(got) != 2 {
		t.Fatalf("paths leaving the repo not flagged: %q", got)
	}
}
