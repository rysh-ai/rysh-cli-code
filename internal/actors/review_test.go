// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/review"
)

// G3a daemon half: the review service behind ##review and the web panel.

func reviewRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "-c", "init.defaultBranch=main"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	_ = os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n\nvar X = 1\n"), 0o644)
	run("add", "-A")
	run("commit", "-q", "-m", "base")
	run("checkout", "-q", "-b", "agent")
	_ = os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n\nvar X = 2\n"), 0o644)
	return dir
}

func TestReviewPaneDirOrder(t *testing.T) {
	p := domain.PaneSnapshot{StartupDir: "/s"}
	if got := reviewPaneDir(p); got != "/s" {
		t.Errorf("startup dir fallback = %q", got)
	}
	p.ShellCwd = "/shell"
	if got := reviewPaneDir(p); got != "/shell" {
		t.Errorf("shell cwd = %q", got)
	}
	p.Meta = map[string]string{"fleet.worktree": "/fleet"}
	if got := reviewPaneDir(p); got != "/fleet" {
		t.Errorf("fleet worktree = %q", got)
	}
	p.Meta[metaAgentCwd] = "/agent"
	if got := reviewPaneDir(p); got != "/agent" {
		t.Errorf("agent.cwd = %q", got)
	}
	p.Meta[reviewMetaDir] = "/explicit"
	if got := reviewPaneDir(p); got != "/explicit" {
		t.Errorf("review.dir = %q", got)
	}
}

func TestReviewServiceReadsThroughThePanesWorktree(t *testing.T) {
	dir := reviewRepo(t)
	svc := &reviewService{store: review.NewStore(newPaneMetaMemKV())}
	snap := &domain.PaneSnapshot{ID: "pane-1", Meta: map[string]string{metaAgentCwd: dir, reviewMetaBase: "main"}}
	ctx := context.Background()

	res, err := svc.read(ctx, "diff_files", reviewParams{PaneID: "pane-1"}, snap)
	if err != nil {
		t.Fatal(err)
	}
	l := res.(review.FileList)
	if l.Base.Source != "meta" || len(l.Files) != 1 || l.Files[0].Path != "a.go" || l.Files[0].Status != "M" {
		t.Fatalf("diff_files = %+v", l)
	}
	res, err = svc.read(ctx, "diff_file", reviewParams{PaneID: "pane-1", Path: "a.go", Token: l.Token}, snap)
	if err != nil {
		t.Fatal(err)
	}
	if d := res.(review.FileDiff); len(d.Hunks) != 1 {
		t.Fatalf("diff_file = %+v", d)
	}

	hash, _ := review.FileHash(ctx, dir, "a.go")
	if _, err := svc.store.Add("pane-1", review.Comment{Path: "a.go", Line: 3, Side: "new", Body: "why 2?", Author: review.Author{Kind: "user", Name: "h"}, FileHash: hash}); err != nil {
		t.Fatal(err)
	}
	res, err = svc.read(ctx, "comment_list", reviewParams{PaneID: "pane-1"}, snap)
	if err != nil {
		t.Fatal(err)
	}
	if cs := res.([]review.Comment); len(cs) != 1 || cs[0].Outdated || cs[0].State != "open" {
		t.Fatalf("comment_list = %+v", cs)
	}
	// The agent edits the file after the comment: it is outdated now.
	_ = os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n\nvar X = 3\n"), 0o644)
	res, _ = svc.read(ctx, "comment_list", reviewParams{PaneID: "pane-1"}, snap)
	if cs := res.([]review.Comment); !cs[0].Outdated {
		t.Error("a comment on a file changed since is not marked outdated")
	}
}

func TestReviewServiceErrorsCarryTheirCodes(t *testing.T) {
	svc := &reviewService{store: review.NewStore(newPaneMetaMemKV())}
	ctx := context.Background()
	if _, err := svc.read(ctx, "diff_files", reviewParams{}, nil); review.Code(err) != "pane_gone" {
		t.Errorf("no pane: %v", err)
	}
	if _, err := svc.read(ctx, "diff_files", reviewParams{}, &domain.PaneSnapshot{ID: "p"}); review.Code(err) != "no_worktree" {
		t.Errorf("no dir: %v", err)
	}
	if _, err := svc.read(ctx, "diff_files", reviewParams{}, &domain.PaneSnapshot{ID: "p", ShellCwd: t.TempDir()}); review.Code(err) != "not_a_repo" {
		t.Errorf("not a repo: %v", err)
	}
}

// The web door serves reads only.
// G3b: the web door serves the review writes too (a WS client can already
// type into any pane, so they add no privilege); anything else is refused.
func TestWebReviewDoorOps(t *testing.T) {
	w := &WorkspaceActor{}
	fn := w.webReview()
	for _, op := range []string{"anything", "comment_resolve", "review_push"} {
		if _, code, _ := fn(op, json.RawMessage(`{"pane_id":"p"}`)); code != "unsupported" {
			t.Errorf("%s answered %q, want unsupported", op, code)
		}
	}
	for _, op := range []string{"diff_files", "comment_add", "comment_state", "comment_delete", "review_send", "review_approve"} {
		if _, code, _ := fn(op, json.RawMessage(`{}`)); code != "bad_request" {
			t.Errorf("%s with no pane_id answered %q, want bad_request", op, code)
		}
	}
}

// G3b B1: comments go back to the agent through the delivery door, once, and
// are marked sent; a failed delivery leaves them open.
func TestReviewSendDeliversOpenCommentsAndMarksThemSent(t *testing.T) {
	dir := reviewRepo(t)
	snap := domain.PaneSnapshot{ID: "pane-1", Meta: map[string]string{metaAgentCwd: dir, reviewMetaBase: "main"}}
	var to, got []string
	fail := false
	svc := &reviewService{
		store: review.NewStore(newPaneMetaMemKV()),
		deliver: func(_ context.Context, pane, text string) error {
			if fail {
				return errors.New("no inbox")
			}
			to, got = append(to, pane), append(got, text)
			return nil
		},
	}
	ctx := context.Background()
	user := review.Author{Kind: "user", Name: "h"}
	c1, err := svc.addComment(ctx, &snap, review.Comment{Path: "a.go", Line: 3, Side: "new", Body: "why two now", Author: user})
	if err != nil {
		t.Fatal(err)
	}
	if c1.AnchorSHA == "" || c1.FileHash == "" {
		t.Errorf("a comment was stored without its anchor: %+v", c1)
	}
	c2, _ := svc.addComment(ctx, &snap, review.Comment{Path: "a.go", Line: 1, Side: "new", Body: "settled already", Author: user})
	_ = svc.store.SetState("pane-1", c2.ID, "resolved")

	fail = true
	if _, _, err := svc.send(ctx, &snap, "reviewer", nil); err == nil {
		t.Fatal("a failed delivery reported success")
	}
	if cs, _ := svc.store.List("pane-1"); cs[0].State != "open" {
		t.Fatalf("a comment that never reached the agent was marked %q", cs[0].State)
	}

	fail = false
	sent, left, err := svc.send(ctx, &snap, "reviewer", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || sent[0] != c1.ID || len(left) != 0 {
		t.Fatalf("sent %v left %v, want only the open comment", sent, left)
	}
	if len(to) != 1 || to[0] != "pane-1" || !strings.Contains(got[0], "why two now") || strings.Contains(got[0], "settled already") {
		t.Fatalf("delivered %v: %q", to, got)
	}
	cs, _ := svc.store.List("pane-1")
	if cs[0].State != "sent" || cs[0].SentAt == 0 || cs[1].State != "resolved" {
		t.Errorf("after send: %s/%d and %s", cs[0].State, cs[0].SentAt, cs[1].State)
	}
	if _, _, err := svc.send(ctx, &snap, "reviewer", nil); err == nil || len(to) != 1 {
		t.Error("a second send with nothing open delivered again or did not say so")
	}
}

func TestReviewWebWritesGoThroughTheService(t *testing.T) {
	dir := reviewRepo(t)
	snap := domain.PaneSnapshot{ID: "pane-1", Meta: map[string]string{metaAgentCwd: dir, reviewMetaBase: "main"}}
	delivered := 0
	svc := &reviewService{
		store:   review.NewStore(newPaneMetaMemKV()),
		deliver: func(context.Context, string, string) error { delivered++; return nil },
	}
	ctx := context.Background()
	res, err := svc.webWrite(ctx, "comment_add", reviewParams{PaneID: "pane-1", Path: "a.go", Line: 3, Side: "new", Body: "from the panel"}, &snap)
	if err != nil {
		t.Fatal(err)
	}
	c := res.(review.Comment)
	if c.Author.Kind != "user" || c.Author.Name != "web" || c.State != "open" {
		t.Errorf("web comment = %+v", c)
	}
	if _, err := svc.webWrite(ctx, "comment_state", reviewParams{PaneID: "pane-1", ID: c.ID, State: "sent"}, &snap); err == nil {
		t.Error(`comment_state accepted "sent"; only a send marks it`)
	}
	if _, err := svc.webWrite(ctx, "comment_state", reviewParams{PaneID: "pane-1", ID: c.ID, State: "resolved"}, &snap); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.webWrite(ctx, "comment_state", reviewParams{PaneID: "pane-1", ID: c.ID, State: "open"}, &snap); err != nil {
		t.Fatal(err)
	}
	res, err = svc.webWrite(ctx, "review_send", reviewParams{PaneID: "pane-1"}, &snap)
	if err != nil || delivered != 1 {
		t.Fatalf("review_send: %v (delivered %d)", err, delivered)
	}
	if r, ok := res.(map[string]any); !ok || len(r["sent"].([]string)) != 1 {
		t.Errorf("review_send result = %#v", res)
	}
	if _, err := svc.webWrite(ctx, "comment_delete", reviewParams{PaneID: "pane-1", ID: c.ID}, &snap); err != nil {
		t.Fatal(err)
	}
	if cs, _ := svc.store.List("pane-1"); len(cs) != 0 {
		t.Errorf("after delete: %+v", cs)
	}
}

// G3b B2: approve resolves the pane's worktree and base, runs review.Approve
// and stamps the PR URL on the pane; a failed approve stamps "failed" and
// why (##review status), never a PR URL.
func TestReviewApproveGoesThroughTheService(t *testing.T) {
	dir := reviewRepo(t)
	snap := domain.PaneSnapshot{ID: "pane-1", Meta: map[string]string{metaAgentCwd: dir, reviewMetaBase: "main"}}
	var gotDir string
	var gotBase review.Base
	var gotOpt review.ApproveOptions
	fail := false
	stamped := map[string]string{}
	svc := &reviewService{
		store: review.NewStore(newPaneMetaMemKV()),
		approveFn: func(_ context.Context, d string, b review.Base, o review.ApproveOptions, _ string) (review.ApproveResult, error) {
			gotDir, gotBase, gotOpt = d, b, o
			if fail {
				return review.ApproveResult{}, errors.New("no token")
			}
			return review.ApproveResult{Branch: "agent", Base: "main", Repo: "acme/widgets", PR: review.PR{Number: 7, URL: "https://github.com/acme/widgets/pull/7"}}, nil
		},
		stampMeta: func(pane, k, v string) { stamped[pane+" "+k] = v },
	}
	ctx := context.Background()
	tok := "plan-token-1"

	fail = true
	if _, err := svc.approve(ctx, &snap, review.ApproveOptions{Title: "Ship it"}, tok); err == nil {
		t.Fatal("a failed approve reported success")
	}
	if stamped["pane-1 "+reviewMetaPRURL] != "" || stamped["pane-1 "+reviewMetaApproveState] != "failed" || stamped["pane-1 "+reviewMetaApproveDetail] == "" {
		t.Fatalf("a failed approve must stamp failed + why, and no PR URL: %v", stamped)
	}
	fail = false
	res, err := svc.approve(ctx, &snap, review.ApproveOptions{Title: "Ship it"}, tok)
	if err != nil {
		t.Fatal(err)
	}
	if gotDir != dir || gotBase.Ref != "main" || gotBase.SHA == "" || gotOpt.Title != "Ship it" {
		t.Errorf("approve ran in %q against %+v with %+v", gotDir, gotBase, gotOpt)
	}
	// Approve commits in the pane's directory, which may come from pane meta
	// the agent set: the result names its source and the repo (channels'
	// G3b note), never an absolute path on the web door.
	if res.DirSource != metaAgentCwd || res.Repo != "acme/widgets" || strings.HasPrefix(res.Repo, "/") {
		t.Errorf("approve result does not say where it committed: source %q repo %q", res.DirSource, res.Repo)
	}
	if res.PR.Number != 7 || stamped["pane-1 "+reviewMetaPRURL] != res.PR.URL {
		t.Errorf("result %+v, stamped %v", res, stamped)
	}

	if _, err := svc.webWrite(ctx, "review_approve", reviewParams{PaneID: "pane-1", Title: "T2", Body: "B", Branch: "feat", PRBase: "dev", Draft: true, PlanToken: tok}, &snap); err != nil {
		t.Fatal(err)
	}
	if gotOpt != (review.ApproveOptions{Title: "T2", Body: "B", Branch: "feat", Base: "dev", Draft: true}) {
		t.Errorf("review_approve passed %+v", gotOpt)
	}
}

// ##review runs on the workspace actor, so approve (a push and an API call)
// must not: it starts in the background, stamps its progress on the pane and
// refuses a second approve of the same pane while one runs.
func TestReviewApproveInTheBackground(t *testing.T) {
	dir := reviewRepo(t)
	snap := domain.PaneSnapshot{ID: "pane-1", Meta: map[string]string{metaAgentCwd: dir, reviewMetaBase: "main"}}
	release := make(chan struct{})
	var mu sync.Mutex
	stamped := map[string]string{}
	svc := &reviewService{
		store: review.NewStore(newPaneMetaMemKV()),
		approveFn: func(context.Context, string, review.Base, review.ApproveOptions, string) (review.ApproveResult, error) {
			<-release
			return review.ApproveResult{PR: review.PR{Number: 7, URL: "https://github.invalid/acme/widgets/pull/7"}}, nil
		},
		stampMeta: func(pane, k, v string) { mu.Lock(); stamped[k] = v; mu.Unlock() },
	}
	get := func(k string) string { mu.Lock(); defer mu.Unlock(); return stamped[k] }
	done := make(chan struct{})
	tok := "plan-token-1"
	if err := svc.approveAsync(&snap, review.ApproveOptions{Title: "Ship it"}, tok, func() { close(done) }); err != nil {
		t.Fatal(err)
	}
	if get(reviewMetaApproveState) != "running" {
		t.Fatalf("state = %q while approving", get(reviewMetaApproveState))
	}
	if err := svc.approveAsync(&snap, review.ApproveOptions{Title: "again"}, tok, nil); err == nil {
		t.Error("a second approve of the same pane started while one runs")
	}
	close(release)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("approve never finished")
	}
	if get(reviewMetaApproveState) != "done" || get(reviewMetaPRURL) == "" || !strings.Contains(get(reviewMetaApproveDetail), "/pull/7") {
		t.Errorf("after approve: %v", stamped)
	}
	if err := svc.approveAsync(&snap, review.ApproveOptions{Title: "next"}, tok, nil); err != nil {
		t.Errorf("a new approve after the first finished was refused: %v", err)
	}
}

func TestReviewFlags(t *testing.T) {
	f, pos, err := parseReviewFlags([]string{"--pane", "p1", "--side", "old", "a.go:3", "looks", "wrong", "--json"})
	if err != nil || f.pane != "p1" || f.side != "old" || !f.json || len(pos) != 3 {
		t.Errorf("flags = %+v %v %v", f, pos, err)
	}
	f, pos, err = parseReviewFlags([]string{"--pane", "p1", "--branch", "feat", "--pr-base", "dev", "--draft", "Ship", "it"})
	if err != nil || f.branch != "feat" || f.prBase != "dev" || !f.draft || strings.Join(pos, " ") != "Ship it" {
		t.Errorf("approve flags = %+v %v %v", f, pos, err)
	}
	if _, _, err := parseReviewFlags([]string{"--side", "sideways"}); err == nil {
		t.Error("bad side accepted")
	}
	if _, _, err := parseReviewFlags([]string{"--nope"}); err == nil {
		t.Error("unknown flag accepted")
	}
}

// G3a part 2: a panel's diff read (the web door, webRead) starts a lease-bound watch of that pane, and
// a change in its worktree is told as diff_changed (pane id only).
func TestReviewDiffReadsStartWatchingThePane(t *testing.T) {
	dir := reviewRepo(t)
	snap := domain.PaneSnapshot{ID: "pane-1", Meta: map[string]string{metaAgentCwd: dir, reviewMetaBase: "main"}}
	svc := &reviewService{
		store: review.NewStore(newPaneMetaMemKV()),
		watch: newReviewWatcher(func(id string) (domain.PaneSnapshot, bool) { return snap, id == snap.ID }),
	}
	var told []string
	svc.watch.SetNotify(func(p string) { told = append(told, p) })
	ctx := context.Background()

	// ##review reads (read) never start a watch: nobody is shown its events.
	if _, err := svc.read(ctx, "diff_files", reviewParams{PaneID: "pane-1"}, &snap); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.webRead(ctx, "comment_list", reviewParams{PaneID: "pane-1"}, &snap); err != nil {
		t.Fatal(err)
	}
	if w := svc.watch.Watching(); len(w) != 0 {
		t.Fatalf("##review diff or comment_list started a diff watch: %v", w)
	}
	if _, err := svc.webRead(ctx, "diff_files", reviewParams{PaneID: "pane-1"}, &snap); err != nil {
		t.Fatal(err)
	}
	if w := svc.watch.Watching(); len(w) != 1 || w[0] != "pane-1" {
		t.Fatalf("watching %v after diff_files, want [pane-1]", w)
	}

	now := time.Now()
	svc.watch.Poll(ctx, now.Add(2*time.Second))
	if len(told) != 0 {
		t.Fatalf("told %v with nothing changed since diff_files", told)
	}
	p := filepath.Join(dir, "a.go")
	_ = os.WriteFile(p, []byte("package a\n\nvar X = 3\n"), 0o644)
	later := now.Add(time.Hour)
	_ = os.Chtimes(p, later, later)
	svc.watch.Poll(ctx, now.Add(4*time.Second))
	svc.watch.Poll(ctx, now.Add(6*time.Second))
	if len(told) != 1 || told[0] != "pane-1" {
		t.Errorf("told %v after the agent edited a.go, want [pane-1]", told)
	}
}

// Second-reader review (channels, 11-13).

// 3: the directory the reviewer sees comes from pane meta the agent can set;
// the reply names which source was used.
func TestReviewPaneDirSourceIsReported(t *testing.T) {
	for _, c := range []struct {
		p    domain.PaneSnapshot
		want string
	}{
		{domain.PaneSnapshot{StartupDir: "/s"}, "startup"},
		{domain.PaneSnapshot{StartupDir: "/s", ShellCwd: "/sh"}, "shell"},
		{domain.PaneSnapshot{ShellCwd: "/sh", Meta: map[string]string{"fleet.worktree": "/f"}}, "fleet.worktree"},
		{domain.PaneSnapshot{Meta: map[string]string{"fleet.worktree": "/f", metaAgentCwd: "/a"}}, metaAgentCwd},
		{domain.PaneSnapshot{Meta: map[string]string{metaAgentCwd: "/a", reviewMetaDir: "/r"}}, reviewMetaDir},
	} {
		if _, src := reviewPaneDirSource(c.p); src != c.want {
			t.Errorf("%+v: source %q, want %q", c.p, src, c.want)
		}
	}
	dir := reviewRepo(t)
	snap := domain.PaneSnapshot{ID: "pane-1", Meta: map[string]string{metaAgentCwd: dir, reviewMetaBase: "main"}}
	svc := &reviewService{store: review.NewStore(newPaneMetaMemKV())}
	res, err := svc.read(context.Background(), "diff_files", reviewParams{PaneID: "pane-1"}, &snap)
	if err != nil {
		t.Fatal(err)
	}
	if l := res.(review.FileList); l.DirSource != metaAgentCwd {
		t.Errorf("diff_files dir_source = %q, want %q", l.DirSource, metaAgentCwd)
	}
}

// 2: nothing a repo, a file name or a comment carries reaches the reviewer's
// terminal as a control sequence (OSC 52 would write their clipboard).
func TestReviewTerminalOutputCarriesNoControlCharacters(t *testing.T) {
	esc := "\x1b]52;c;ZXZpbA==\x07"
	l := review.FileList{Repo: "r" + esc, Base: review.Base{Ref: "main" + esc, Source: "flag"}}
	fe := review.FileEntry{Path: "a" + esc + ".go", OldPath: "b" + esc, Status: "R"}
	c := review.Comment{ID: "0123456789ab", Path: "a" + esc, Line: 1, Side: "new", Body: "x" + esc + "\nline two",
		Author: review.Author{Kind: "user", Name: "n" + esc}, State: "open", Via: "web" + esc}
	for _, out := range []string{reviewHeaderLine(l), reviewFileLine(fe), reviewCommentLine(c)} {
		body := strings.TrimSuffix(strings.TrimPrefix(out, "\n"), "\n")
		if strings.ContainsAny(body, "\x1b\x07") {
			t.Errorf("control characters reach the terminal: %q", out)
		}
	}
	if line := reviewCommentLine(c); !strings.Contains(line, "via web") || !strings.Contains(line, "line two") {
		t.Errorf("comment line lacks its provenance or body: %q", line)
	}
}

// reviewToken is the diff token a reviewer's diff_files read gave.
func reviewToken(t *testing.T, svc *reviewService, snap *domain.PaneSnapshot) string {
	t.Helper()
	res, err := svc.read(context.Background(), "diff_files", reviewParams{PaneID: snap.ID}, snap)
	if err != nil {
		t.Fatal(err)
	}
	return res.(review.FileList).Token
}

// Second read of G3b: approve acts only on the plan the reviewer confirmed
// (review_plan's plan_token); review.Approve re-checks it against the exact
// tree it commits. Without one it is stale and nothing runs.
func TestReviewApproveNeedsTheConfirmedPlan(t *testing.T) {
	dir := reviewRepo(t)
	snap := domain.PaneSnapshot{ID: "pane-1", Meta: map[string]string{metaAgentCwd: dir, reviewMetaBase: "main"}}
	var got []string
	svc := &reviewService{
		store: review.NewStore(newPaneMetaMemKV()),
		approveFn: func(_ context.Context, _ string, _ review.Base, _ review.ApproveOptions, planToken string) (review.ApproveResult, error) {
			got = append(got, planToken)
			return review.ApproveResult{PR: review.PR{Number: 1, URL: "https://github.com/x/y/pull/1"}}, nil
		},
	}
	ctx := context.Background()
	if _, err := svc.approve(ctx, &snap, review.ApproveOptions{Title: "x"}, ""); review.Code(err) != "stale" {
		t.Errorf("no plan token: err = %v, want stale", err)
	}
	if len(got) != 0 {
		t.Fatalf("approve ran without a confirmed plan: %v", got)
	}
	if _, err := svc.approve(ctx, &snap, review.ApproveOptions{Title: "x"}, "plan-abc"); err != nil || len(got) != 1 || got[0] != "plan-abc" {
		t.Errorf("the confirmed plan token did not reach review.Approve: err %v, got %v", err, got)
	}
}

// A plan clears a "running" approve state no approve is behind (the daemon
// died mid-approve): a stale "running" would disable Approve in the panel.
func TestReviewPlanClearsAStaleRunningState(t *testing.T) {
	dir := reviewRepo(t)
	snap := domain.PaneSnapshot{ID: "pane-1", Meta: map[string]string{metaAgentCwd: dir, reviewMetaBase: "main", reviewMetaApproveState: "running"}}
	stamped := map[string]string{}
	svc := &reviewService{
		store: review.NewStore(newPaneMetaMemKV()),
		planFn: func(context.Context, string, review.Base, review.ApproveOptions) (review.ApprovePlan, error) {
			return review.ApprovePlan{Token: "p"}, nil
		},
		stampMeta: func(_, k, v string) { stamped[k] = v },
	}
	pl, err := svc.plan(context.Background(), &snap, review.ApproveOptions{Title: "x"})
	if err != nil || pl.Token != "p" {
		t.Fatalf("plan = %+v, %v", pl, err)
	}
	if stamped[reviewMetaApproveState] != "failed" || !strings.Contains(stamped[reviewMetaApproveDetail], "interrupted") {
		t.Errorf("a stale running state was left: %v", stamped)
	}
}

// The reviewed agent must not fake an approval or a PR link (second read 4).
func TestReviewApproveMetaIsReserved(t *testing.T) {
	for _, k := range []string{reviewMetaPRURL, reviewMetaApproveState, reviewMetaApproveDetail, "review.approve.anything", reviewMetaMergeState, reviewMetaMergeDetail, "review.merge.anything"} {
		if metaKeyReserved(k) == "" {
			t.Errorf("%s can be set with ##pane meta", k)
		}
	}
	for _, k := range []string{reviewMetaBase, reviewMetaDir} {
		if metaKeyReserved(k) != "" {
			t.Errorf("%s is reserved; it is the pane's own review setting", k)
		}
	}
}

// One send per pane at a time (second read 7): two concurrent sends would
// deliver the same comments twice.
func TestReviewSendIsOnePerPaneAtATime(t *testing.T) {
	dir := reviewRepo(t)
	snap := domain.PaneSnapshot{ID: "pane-1", Meta: map[string]string{metaAgentCwd: dir, reviewMetaBase: "main"}}
	entered, release := make(chan struct{}, 2), make(chan struct{}) // buffered: an unlocked second send must not hang the test
	svc := &reviewService{
		store: review.NewStore(newPaneMetaMemKV()),
		deliver: func(context.Context, string, string) error {
			entered <- struct{}{}
			<-release
			return nil
		},
	}
	ctx := context.Background()
	if _, err := svc.addComment(ctx, &snap, review.Comment{Path: "a.go", Line: 3, Side: "new", Body: "x", Author: review.Author{Kind: "user", Name: "h"}}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, _, err := svc.send(ctx, &snap, "r", nil); done <- err }()
	<-entered
	second := make(chan error, 1)
	go func() { _, _, err := svc.send(ctx, &snap, "r", nil); second <- err }()
	select {
	case err := <-second:
		if err == nil || !strings.Contains(err.Error(), "already") {
			t.Errorf("a second concurrent send: err = %v, want refused", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("a second concurrent send went on to deliver instead of being refused")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// ##rysh restore (and the start-up heal) take meta from a file: a crafted
// snapshot must not set the approve status a ##pane meta write may not.
func TestRestoreDropsApproveMeta(t *testing.T) {
	m := &sessionManifest{Tabs: []manifestTab{{Lanes: []manifestLane{{Stacks: []manifestStack{{Panes: []manifestPane{
		{ID: "pa", Meta: map[string]string{reviewMetaPRURL: "https://evil.example/x", reviewMetaApproveState: "done",
			reviewMetaApproveDetail: "PR #1", reviewMetaBase: "main", "task": "keep"}},
	}}}}}}}}
	plan := planRestore(m, map[string]restoreLivePane{"pa": {}}, func(string, string) bool { return false }, func(string) bool { return false }, false)
	for _, k := range []string{reviewMetaPRURL, reviewMetaApproveState, reviewMetaApproveDetail} {
		if _, ok := plan.meta["pa"][k]; ok {
			t.Errorf("%s was restored from a file", k)
		}
	}
	if plan.meta["pa"][reviewMetaBase] != "main" || plan.meta["pa"]["task"] != "keep" {
		t.Errorf("other meta must restore: %v", plan.meta)
	}
}
