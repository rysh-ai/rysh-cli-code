// SPDX-License-Identifier: Apache-2.0

package autoplan

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// SWARM a (sprint 0.2.28 row, design 141-swarm.md): `##swarm <n> <prompt>` asks
// the planner seat for N independent parts, each with the paths it may change;
// overlapping parts are refused before any pane starts, and only a valid split
// becomes N tasks. RED on purpose: GREEN is SWARM b (0.2.29, with cli-core).

type sink struct {
	added []string
	fail  int // fail the n-th Add (1-based); 0 = never
}

func (s *sink) Add(_ context.Context, title, body string, scope []string) (string, error) {
	if s.fail > 0 && len(s.added)+1 == s.fail {
		return "", errors.New("board refused")
	}
	s.added = append(s.added, title+" | "+strings.Join(scope, ","))
	return "t" + string(rune('0'+len(s.added))), nil
}

const threeParts = `{"parts":[
 {"id":1,"title":"api","do":"add the route","done_when":"route test passes","scope":["internal/api/"]},
 {"id":2,"title":"web","do":"add the page","done_when":"page test passes","scope":["web/src/pages/","web/src/api/client.ts"]},
 {"id":3,"title":"docs","do":"document it","done_when":"docs build","scope":["docs/"]}],
 "merge":"combine the three branches and run the api and web tests"}`

func TestSplitReturnsNDisjointTasks(t *testing.T) {
	p := &script{planner: []string{threeParts}}
	s, err := SplitGoal(context.Background(), p, "ship the route with a page and docs", 3)
	if err != nil {
		t.Fatalf("SplitGoal: %v", err)
	}
	if len(s.Parts) != 3 || s.Merge == "" {
		t.Fatalf("split = %+v, want 3 parts and a merge step", s)
	}
	for _, pt := range s.Parts {
		if pt.Do == "" || pt.DoneWhen == "" || len(pt.Scope) == 0 {
			t.Fatalf("part %d is missing do, done_when or scope: %+v", pt.ID, pt)
		}
	}
	if len(p.calls) != 1 || !strings.Contains(p.calls[0].prompt, "3") {
		t.Fatalf("planner asked %d times, want once with N=3 in the prompt", len(p.calls))
	}
	// A wrong count is repaired once, then refused.
	p = &script{planner: []string{`{"parts":[{"id":1,"title":"a","do":"x","done_when":"y","scope":["a/"]}],"merge":"m"}`, threeParts}}
	if s, err := SplitGoal(context.Background(), p, "g", 3); err != nil || len(s.Parts) != 3 || len(p.calls) != 2 {
		t.Fatalf("repair turn: split %+v err %v calls %d", s, err, len(p.calls))
	}
}

func TestSplitRefusesOverlappingScopes(t *testing.T) {
	for name, scopes := range map[string][2]string{
		"same dir":       {`"internal/api/"`, `"internal/api/"`},
		"parent child":   {`"internal/"`, `"internal/api/x.go"`},
		"file in dir":    {`"web/src/a.ts"`, `"web/src/"`},
		"whole repo":     {`"."`, `"docs/"`},
		"dot dot escape": {`"../other/"`, `"docs/"`},
		"absolute":       {`"/etc/"`, `"docs/"`},
	} {
		raw := `{"parts":[{"id":1,"title":"a","do":"x","done_when":"y","scope":[` + scopes[0] + `]},` +
			`{"id":2,"title":"b","do":"x","done_when":"y","scope":[` + scopes[1] + `]}],"merge":"m"}`
		if _, err := ParseSplit(raw, 2); err == nil {
			t.Errorf("%s: %s and %s accepted, want refused", name, scopes[0], scopes[1])
		}
	}
	// Siblings that only share a name prefix are disjoint.
	ok := `{"parts":[{"id":1,"title":"a","do":"x","done_when":"y","scope":["internal/api/"]},` +
		`{"id":2,"title":"b","do":"x","done_when":"y","scope":["internal/apikeys/"]}],"merge":"m"}`
	if _, err := ParseSplit(ok, 2); err != nil {
		t.Errorf("internal/api/ and internal/apikeys/ refused: %v", err)
	}
}

func TestSplitCreatesTaskPerPart(t *testing.T) {
	s, err := ParseSplit(threeParts, 3)
	if err != nil {
		t.Fatalf("ParseSplit: %v", err)
	}
	b := &sink{}
	ids, err := CreateTasks(context.Background(), b, s)
	if err != nil || len(ids) != 3 || len(b.added) != 3 {
		t.Fatalf("CreateTasks = %v, %v; added %v", ids, err, b.added)
	}
	if !strings.HasPrefix(b.added[0], "api | internal/api/") || !strings.HasPrefix(b.added[2], "docs | docs/") {
		t.Fatalf("tasks not one per part in id order: %v", b.added)
	}
	// An invalid split creates nothing.
	b = &sink{}
	if _, err := CreateTasks(context.Background(), b, Split{Parts: s.Parts[:1]}); err == nil || len(b.added) != 0 {
		t.Fatalf("a split with no merge step created %v (err %v)", b.added, err)
	}
	// A board error stops at once and names the part.
	b = &sink{fail: 2}
	if _, err := CreateTasks(context.Background(), b, s); err == nil || !strings.Contains(err.Error(), "web") {
		t.Fatalf("board error on part 2: err %v", err)
	}
}
