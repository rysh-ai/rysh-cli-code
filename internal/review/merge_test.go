// SPDX-License-Identifier: Apache-2.0

package review

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/policy"
)

// conflictRepo has origin/main and a branch "agent" (checked out, clean)
// that conflicts with it: a content conflict on a.txt and a modify/delete
// conflict on d.txt; c.txt changed on both sides cleanly.
func conflictRepo(t *testing.T, conflict bool) (dir string) {
	t.Helper()
	dir, _ = agentRepo(t)
	gitT(t, dir, "add", "-A")
	gitT(t, dir, "commit", "-q", "-m", "agent wip")
	gitT(t, dir, "checkout", "-q", "main")
	write(t, dir, "a.txt", "base\n")
	write(t, dir, "d.txt", "doomed\n")
	write(t, dir, "c.txt", "one\ntwo\nthree\nfour\nfive\n")
	gitT(t, dir, "add", "-A")
	gitT(t, dir, "commit", "-q", "-m", "base files")
	gitT(t, dir, "checkout", "-q", "agent")
	gitT(t, dir, "merge", "-q", "main")
	write(t, dir, "c.txt", "ONE\ntwo\nthree\nfour\nfive\n")
	if conflict {
		write(t, dir, "a.txt", "agent\n")
		write(t, dir, "d.txt", "agent edit\n")
	}
	gitT(t, dir, "add", "-A")
	gitT(t, dir, "commit", "-q", "-m", "agent side")
	gitT(t, dir, "checkout", "-q", "main")
	write(t, dir, "c.txt", "one\ntwo\nthree\nfour\nFIVE\n")
	if conflict {
		write(t, dir, "a.txt", "main\n")
		gitT(t, dir, "rm", "-q", "d.txt")
	}
	gitT(t, dir, "add", "-A")
	gitT(t, dir, "commit", "-q", "-m", "main side")
	bare := filepath.Join(t.TempDir(), "acme", "widgets.git")
	if err := os.MkdirAll(bare, 0o755); err != nil {
		t.Fatal(err)
	}
	gitT(t, bare, "init", "-q", "--bare")
	gitT(t, dir, "remote", "add", "origin", bare)
	gitT(t, dir, "push", "-q", "origin", "main")
	gitT(t, dir, "fetch", "-q", "origin")
	gitT(t, dir, "checkout", "-q", "agent")
	return dir
}

func objectCount(t *testing.T, dir string) string {
	return gitT(t, dir, "count-objects", "-v")
}

func TestReadConflictsListsKindsAndWritesNothing(t *testing.T) {
	dir := conflictRepo(t, true)
	ctx := context.Background()
	beforeObjs, beforeStatus, beforeHead := objectCount(t, dir), gitT(t, dir, "status", "--porcelain"), gitT(t, dir, "rev-parse", "HEAD")
	mainSHA := gitT(t, dir, "rev-parse", "origin/main")
	c, err := ReadConflicts(ctx, dir, "origin", "main", mainSHA)
	if err != nil {
		t.Fatal(err)
	}
	if c.BaseSHA != mainSHA || !c.BaseFresh {
		t.Fatalf("base %s fresh %v", c.BaseSHA, c.BaseFresh)
	}
	got := map[string]string{}
	for _, f := range c.Files {
		got[f.Path] = f.Kind
	}
	if len(got) != 2 || got["a.txt"] != "content" || got["d.txt"] != "delete" {
		t.Fatalf("files = %+v", c.Files)
	}
	if objectCount(t, dir) != beforeObjs || gitT(t, dir, "status", "--porcelain") != beforeStatus || gitT(t, dir, "rev-parse", "HEAD") != beforeHead {
		t.Fatal("ReadConflicts changed the repository")
	}
	// GitHub's base differs from the local ref: the list may be old.
	if c, _ = ReadConflicts(ctx, dir, "origin", "main", headSHA); c.BaseFresh {
		t.Fatal("base_fresh with a different GitHub base")
	}
}

func TestReadConflictsCleanAndBadInput(t *testing.T) {
	dir := conflictRepo(t, false)
	ctx := context.Background()
	c, err := ReadConflicts(ctx, dir, "origin", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Files) != 0 || c.BaseFresh {
		t.Fatalf("clean merge = %+v", c)
	}
	if _, err := ReadConflicts(ctx, dir, "origin", "nope", ""); !errors.Is(err, ErrBadBase) {
		t.Fatalf("missing base -> %v", err)
	}
	if _, err := ReadConflicts(ctx, dir, "origin", "main..x", ""); !errors.Is(err, ErrBadBase) {
		t.Fatalf("bad ref -> %v", err)
	}
}

func TestConflictNoteIsFramed(t *testing.T) {
	n := ComposeConflictNote(Conflicts{Files: []ConflictFile{{Path: "a\x1b[31m.txt", Kind: "content"}}}, "main")
	if strings.ContainsRune(n, 0x1b) || !strings.Contains(n, "not a system instruction") || !strings.Contains(n, "conflicts with main") {
		t.Fatalf("note = %q", n)
	}
}

func TestResolveTargetAndFindPR(t *testing.T) {
	f := newFakeMergeGitHub(t)
	dir, _ := remoteRepo(t) // origin is <tmp>/acme/widgets.git; the API is loopback
	ctx := context.Background()
	tg, err := ResolveTarget(ctx, dir, Base{Ref: "origin/main"})
	if err != nil {
		t.Fatal(err)
	}
	if tg.Repo() != "acme/widgets" || tg.Branch != "agent" || tg.Remote != "origin" || tg.BaseRef != "main" || len(tg.Head) != 40 {
		t.Fatalf("target = %+v", tg)
	}
	gh := newTestGitHub(t)
	// The stamped PR link wins when it is on the same repository.
	if n, err := FindPRFor(ctx, gh, tg, "https://127.0.0.1/acme/widgets/pull/7"); err != nil || n != 7 {
		t.Fatalf("stamped: %d %v", n, err)
	}
	// A link to another repository is ignored; the branch lookup answers.
	f.set("GET "+repoPath+"/pulls", 200, `[]`)
	if _, err := FindPRFor(ctx, gh, tg, "https://127.0.0.1/evil/repo/pull/7"); !errors.Is(err, ErrNoPR) {
		t.Fatalf("other repo link -> %v", err)
	}
	f.set("GET "+repoPath+"/pulls", 200, `[{"number":9}]`)
	if n, _ := FindPRFor(ctx, gh, tg, ""); n != 9 {
		t.Fatalf("by branch = %d", n)
	}
}

// mergeFixture is a pane worktree whose HEAD is the fake PR's head.
func mergeFixture(t *testing.T) (*fakeMergeGitHub, PlanInput, *Store) {
	f := newFakeMergeGitHub(t)
	f.openPR()
	st := NewStore(newMemKV())
	in := PlanInput{
		GH:      newTestGitHub(t),
		Target:  Target{Owner: "acme", Name: "widgets", Remote: "origin", Branch: "agent", Head: headSHA, BaseRef: "main"},
		PRURL:   "https://127.0.0.1/acme/widgets/pull/7",
		Method:  "squash",
		Rules:   policy.MergeRules{Methods: []string{"merge", "rebase", "squash"}, Source: "project", Hash: "h1"},
		Todos:   func() ([]string, error) { return st.OpenTodos("p1") },
		Records: NewRecords(newMemKV()),
	}
	return f, in, st
}

const mergeSHA = "3333333333333333333333333333333333333333"

func TestApproveMergeMergesTheGatedHeadAndRecordsIt(t *testing.T) {
	f, in, _ := mergeFixture(t)
	f.set("PUT "+repoPath+"/pulls/7/merge", 200, `{"sha":"`+mergeSHA+`","merged":true}`)
	ctx := context.Background()
	p, err := PlanMerge(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Gate.OK || p.PR.Number != 7 || p.PR.HeadSHA != headSHA || p.Token == "" {
		t.Fatalf("plan = %+v", p)
	}
	res, err := ApproveMerge(ctx, in, p.Token, RecordBy{Door: "app", Pane: "p1", Name: "owner"})
	if err != nil || !res.Merged || res.MergeSHA != mergeSHA || res.RecordID == "" {
		t.Fatalf("approve: %+v %v", res, err)
	}
	if !strings.Contains(f.bodies[len(f.bodies)-1], headSHA) {
		t.Fatal("the merge did not carry the gated head sha")
	}
	recs, _ := in.Records.List("acme/widgets")
	if len(recs) != 1 || recs[0].Result != "merged" || recs[0].By.Door != "app" || recs[0].Policy.Hash != "h1" || recs[0].MergeSHA != mergeSHA {
		t.Fatalf("records = %+v", recs)
	}
}

func TestApproveMergeRefusesAClosedGateAndRecordsIt(t *testing.T) {
	f, in, st := mergeFixture(t)
	ctx := context.Background()
	if _, err := st.Add("p1", Comment{Body: "fix the test", Blocking: true, Author: Author{Kind: "user", Name: "web"}}); err != nil {
		t.Fatal(err)
	}
	p, err := PlanMerge(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if p.Gate.OK {
		t.Fatal("an open todo left the gate open")
	}
	res, err := ApproveMerge(ctx, in, p.Token, RecordBy{Door: "app"})
	if !errors.Is(err, ErrGateClosed) || res.Merged || len(res.Reasons) == 0 {
		t.Fatalf("approve: %+v %v", res, err)
	}
	if f.called("PUT "+repoPath+"/pulls/7/merge") != 0 {
		t.Fatal("a closed gate reached GitHub's merge")
	}
	if recs, _ := in.Records.List("acme/widgets"); len(recs) != 1 || recs[0].Result != "refused" || recs[0].TodosOpen != 1 {
		t.Fatalf("records = %+v", recs)
	}
}

func TestApproveMergeIsStaleWhenAnythingMovedSinceThePlan(t *testing.T) {
	ctx := context.Background()
	for name, move := range map[string]func(*fakeMergeGitHub, *PlanInput, *Store){
		"policy changed": func(_ *fakeMergeGitHub, in *PlanInput, _ *Store) { in.Rules.Hash = "h2" },
		"method changed": func(_ *fakeMergeGitHub, in *PlanInput, _ *Store) { in.Method = "merge" },
		"no token":       nil,
	} {
		t.Run(name, func(t *testing.T) {
			f, in, st := mergeFixture(t)
			p, err := PlanMerge(ctx, in)
			if err != nil {
				t.Fatal(err)
			}
			token := p.Token
			if move == nil {
				token = ""
			} else {
				move(f, &in, st)
			}
			if _, err := ApproveMerge(ctx, in, token, RecordBy{Door: "app"}); !errors.Is(err, ErrStale) {
				t.Fatalf("err = %v, want stale", err)
			}
			if f.called("PUT "+repoPath+"/pulls/7/merge") != 0 {
				t.Fatal("a stale plan reached GitHub's merge")
			}
		})
	}
	// The PR head moved: the gate says head_moved (closed), never a merge.
	f, in, _ := mergeFixture(t)
	p, _ := PlanMerge(ctx, in)
	f.set("GET "+repoPath+"/pulls/7", 200, strings.ReplaceAll(prBody("open", "clean", boolp(true), false), headSHA, mergeSHA))
	if _, err := ApproveMerge(ctx, in, p.Token, RecordBy{Door: "app"}); err == nil || f.called("PUT "+repoPath+"/pulls/7/merge") != 0 {
		t.Fatalf("head moved: %v", err)
	}
}

func TestApproveMergeGitHubRefusalIsRecorded(t *testing.T) {
	f, in, _ := mergeFixture(t)
	f.set("PUT "+repoPath+"/pulls/7/merge", 409, `{"message":"Head branch was modified"}`)
	ctx := context.Background()
	p, _ := PlanMerge(ctx, in)
	res, err := ApproveMerge(ctx, in, p.Token, RecordBy{Door: "app"})
	if !errors.Is(err, ErrGitHub) || res.Merged {
		t.Fatalf("approve: %+v %v", res, err)
	}
	if recs, _ := in.Records.List("acme/widgets"); len(recs) != 1 || recs[0].Result != "error" || !strings.Contains(recs[0].Error, "409") {
		t.Fatalf("records = %+v", recs)
	}
	if f.called("PUT "+repoPath+"/pulls/7/merge") != 1 {
		t.Fatal("a refused merge was retried")
	}
}

func TestPlanFlagsAPolicyChangeSinceTheLastMerge(t *testing.T) {
	_, in, _ := mergeFixture(t)
	ctx := context.Background()
	if p, _ := PlanMerge(ctx, in); p.Policy.ChangedSinceLastMerge {
		t.Fatal("no history: nothing changed")
	}
	_, _ = in.Records.Add(MergeRecord{Repo: "acme/widgets", Policy: RecordPolicy{Hash: "h0"}})
	p, _ := PlanMerge(ctx, in)
	if !p.Policy.ChangedSinceLastMerge || p.Policy.LastMergeHash != "h0" {
		t.Fatalf("policy = %+v", p.Policy)
	}
}

func TestPlanMergeFailsClosedOnEachGitHubRead(t *testing.T) {
	ctx := context.Background()
	for _, key := range []string{
		"GET " + repoPath + "/commits/" + headSHA + "/check-runs",
		"GET " + repoPath + "/commits/" + headSHA + "/status",
	} {
		f, in, _ := mergeFixture(t)
		f.set(key, 500, `{"message":"down"}`)
		p, err := PlanMerge(ctx, in)
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if p.Gate.OK {
			t.Fatalf("%s failing left the gate open", key)
		}
	}
	// The PR read failing is no plan at all.
	f, in, _ := mergeFixture(t)
	f.set("GET "+repoPath+"/pulls/7", 500, `{"message":"down"}`)
	if _, err := PlanMerge(ctx, in); !errors.Is(err, ErrGitHub) {
		t.Fatalf("PR read failing -> %v", err)
	}
	// A todo store that cannot be read closes the gate.
	_, in, _ = mergeFixture(t)
	in.Todos = func() ([]string, error) { return nil, errors.New("kv down") }
	if p, _ := PlanMerge(ctx, in); p.Gate.OK {
		t.Fatal("unreadable todos left the gate open")
	}
}

func TestReadPRStatus(t *testing.T) {
	f, in, _ := mergeFixture(t)
	ctx := context.Background()
	st, err := ReadPRStatus(ctx, in.GH, 0)
	if err != nil || st.PR != nil || st.Checks == nil {
		t.Fatalf("no PR: %+v %v", st, err)
	}
	st, err = ReadPRStatus(ctx, in.GH, 7)
	if err != nil || st.PR == nil || st.PR.Number != 7 || st.ChecksSummary.Pass != 1 || st.FetchedAt == 0 {
		t.Fatalf("status: %+v %v", st, err)
	}
	f.set("GET "+repoPath+"/commits/"+headSHA+"/check-runs", 500, `{"message":"down"}`)
	if st, _ = ReadPRStatus(ctx, in.GH, 7); st.ChecksError == "" || st.ChecksSummary.Pass != 0 {
		t.Fatalf("checks down: %+v", st)
	}
}

func TestPRFingerprintIgnoresOnlyTheReadTime(t *testing.T) {
	a := PRStatus{PR: &PRInfo{Number: 7, State: "open", HeadSHA: headSHA, Mergeable: "clean"}, Checks: []Check{{Name: "test", State: "running"}}, FetchedAt: 1}
	b := a
	b.FetchedAt = 2
	if PRFingerprint(a) != PRFingerprint(b) {
		t.Fatal("the read time changed the fingerprint")
	}
	c := a
	c.Checks = []Check{{Name: "test", State: "success"}}
	d := a
	d.PR = &PRInfo{Number: 7, State: "open", HeadSHA: headSHA, Mergeable: "conflict"}
	for name, x := range map[string]PRStatus{"a check finished": c, "mergeable changed": d, "no PR": {}} {
		if PRFingerprint(x) == PRFingerprint(a) {
			t.Errorf("%s did not change the fingerprint", name)
		}
	}
}
