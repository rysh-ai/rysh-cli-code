// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/review"
)

// Design 139 wiring (rysh-lead 12-23, rule 0k): `##review pr <n>` starts the
// gated reviewer and `##review pr <n> post` posts its findings, end to end on
// a local repository and a fake GitHub (no network).

type reviewPRCalls struct {
	gh     int
	lines  []string
	marks  []string
	prompt string
}

func reviewPRCmdFixture(t *testing.T, gh reviewPRGitHub) (*reviewPRRun, *reviewPRCalls, string) {
	t.Helper()
	withPlanFirstSettings(t, fakePlanFirstJSON)
	withManagedClaudeSettings(t)
	repo := reviewRepo(t)
	head := reviewPRTestCommit(t, repo, map[string]string{"a.go": "package a\n\nfunc New() {}\n"}, nil)
	if f, ok := gh.(*fakeReviewGH); ok {
		f.head = head
	}
	ryshDir := filepath.Join(t.TempDir(), ".rysh")
	c := &reviewPRCalls{}
	r := &reviewPRRun{
		ryshDir: ryshDir,
		repoDir: repo,
		gitHub: func(ctx context.Context, dir string) (reviewPRGitHub, error) {
			c.gh++
			if dir != repo {
				t.Errorf("GitHub resolved from %s, want the pane's repository", dir)
			}
			return gh, nil
		},
		planCheck:  func() error { return nil },
		newSession: func() string { return goodSID },
		prompt:     func() (string, error) { return reviewActionDefaults["review-pr"], nil },
		stagePrompt: func(b []byte) (string, error) {
			c.prompt = string(b)
			p := filepath.Join(t.TempDir(), "prompt")
			return p, os.WriteFile(p, b, 0o600)
		},
		exec:       func(line string) error { c.lines = append(c.lines, line); return nil },
		mark:       func(v string) error { c.marks = append(c.marks, v); return nil },
		transcript: func(sid string) (string, error) { return "", errors.New("no transcript") },
	}
	return r, c, head
}

func TestReviewPRCommandStartsTheReviewer(t *testing.T) {
	gh := &fakeReviewGH{}
	r, c, head := reviewPRCmdFixture(t, gh)
	msg, err := r.start(context.Background(), 7, "--model opus")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	wt := filepath.Join(r.ryshDir, "review-prs", "pr-7-"+head[:12])
	if len(c.lines) != 1 {
		t.Fatalf("launch lines = %d, want 1", len(c.lines))
	}
	for _, want := range []string{"--session-id " + goodSID, "--permission-mode plan", "--model opus",
		"--setting-sources user", "--strict-mcp-config", "--read-root", wt, `"$` + nativeAgentPromptVar + `"`} {
		if !strings.Contains(c.lines[0], want) {
			t.Errorf("launch line lacks %q:\n%s", want, c.lines[0])
		}
	}
	if len(c.marks) != 1 || c.marks[0] != "7@"+head {
		t.Errorf("pane mark = %v, want 7@<head>", c.marks)
	}
	for _, want := range []string{"#7", head, rpBase, review.FindingsBegin, review.FindingsEnd} {
		if !strings.Contains(c.prompt, want) {
			t.Errorf("first prompt lacks %q", want)
		}
	}
	if sid, err := reviewPRLaunchSession(reviewPRStateDir(r.ryshDir), 7, head); err != nil || sid != goodSID {
		t.Errorf("launch record = %q, %v; want the launch session", sid, err)
	}
	if _, err := os.Stat(filepath.Join(wt, ".rysh-review", "pr.diff")); err != nil {
		t.Errorf("no diff in the reviewer's worktree: %v", err)
	}
	if !strings.Contains(msg, "#7") {
		t.Errorf("message = %q, want it to name the pull request", msg)
	}
}

type closedReviewGH struct{ fakeReviewGH }

func (g *closedReviewGH) PR(ctx context.Context, n int) (review.PRInfo, error) {
	p, err := g.fakeReviewGH.PR(ctx, n)
	p.State = "closed"
	return p, err
}

// Every refusal comes before the pane, the worktree or the records change;
// a plan without pull request review asks GitHub nothing.
func TestReviewPRCommandRefusesBeforeAnythingChanges(t *testing.T) {
	cases := map[string]struct {
		gh   reviewPRGitHub
		edit func(r *reviewPRRun)
		ghOK bool // GitHub may be read before the refusal
		want string
	}{
		"plan without pr review": {gh: &fakeReviewGH{}, edit: func(r *reviewPRRun) {
			r.planCheck = func() error { return errors.New("pull request review is not on your Solo plan") }
		}, want: "not on your Solo plan"},
		"no plan check":         {gh: &fakeReviewGH{}, edit: func(r *reviewPRRun) { r.planCheck = nil }, want: "plan check"},
		"pane busy":             {gh: &fakeReviewGH{}, edit: func(r *reviewPRRun) { r.foreground = "claude" }, want: "claude"},
		"sandbox required":      {gh: &fakeReviewGH{}, edit: func(r *reviewPRRun) { r.sandboxRequired = true }, want: "sandbox"},
		"a widening flag":       {gh: &fakeReviewGH{}, edit: func(r *reviewPRRun) {}, want: "--add-dir"},
		"a closed pull request": {gh: &closedReviewGH{}, edit: func(r *reviewPRRun) {}, ghOK: true, want: "not open"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r, c, head := reviewPRCmdFixture(t, tc.gh)
			if g, ok := tc.gh.(*closedReviewGH); ok {
				g.head = head
			}
			tc.edit(r)
			args := ""
			if name == "a widening flag" {
				args = "--add-dir /"
			}
			_, err := r.start(context.Background(), 7, args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want a refusal naming %q", err, tc.want)
			}
			if len(c.lines) != 0 || len(c.marks) != 0 || c.prompt != "" {
				t.Fatalf("refused but the pane changed: lines %d, marks %v, prompt staged %v", len(c.lines), c.marks, c.prompt != "")
			}
			if !tc.ghOK && c.gh != 0 {
				t.Fatalf("refused but GitHub was asked %d time(s)", c.gh)
			}
			if m, _ := filepath.Glob(filepath.Join(r.ryshDir, "review-prs", "pr-7-*")); len(m) != 0 {
				t.Fatalf("refused but a worktree was made: %v", m)
			}
			if m, _ := filepath.Glob(filepath.Join(reviewPRStateDir(r.ryshDir), "*")); len(m) != 0 {
				t.Fatalf("refused but a record was written: %v", m)
			}
		})
	}
}

func TestReviewPRCommandPostsTheFindingsOnce(t *testing.T) {
	gh := &fakeReviewGH{}
	r, _, head := reviewPRCmdFixture(t, gh)
	if _, err := r.post(context.Background(), 7, ""); err == nil || len(gh.creates) != 0 {
		t.Fatalf("post before any reviewer: err %v, creates %d; want a refusal", err, len(gh.creates))
	}
	if _, err := r.start(context.Background(), 7, ""); err != nil {
		t.Fatalf("start: %v", err)
	}
	block := review.FindingsBegin + "\n" + `{"summary":"one bug","comments":[{"path":"a.go","line":2,"side":"RIGHT","body":"new breaks the caller"}]}` + "\n" + review.FindingsEnd
	line, _ := json.Marshal(map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant",
		"content": []any{map[string]any{"type": "text", "text": block}}}})
	tr := filepath.Join(t.TempDir(), goodSID+".jsonl")
	if err := os.WriteFile(tr, append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	r.transcript = func(sid string) (string, error) {
		if sid != goodSID {
			return "", errors.New("not the launch session")
		}
		return tr, nil
	}
	msg, err := r.post(context.Background(), 7, "")
	if err != nil || !strings.Contains(msg, "posted review") {
		t.Fatalf("post: %q, %v", msg, err)
	}
	if len(gh.creates) != 1 || !strings.HasPrefix(gh.creates[0], head+" ") || !strings.Contains(gh.creates[0], "new breaks the caller") {
		t.Fatalf("creates = %v, want one review at the head with the finding", gh.creates)
	}
	if _, err := r.post(context.Background(), 7, head); err == nil || len(gh.creates) != 1 {
		t.Fatalf("second post: err %v, creates %d; want a refusal", err, len(gh.creates))
	}
	if _, err := r.post(context.Background(), 8, ""); err == nil {
		t.Fatal("post of a pull request with no reviewer was not refused")
	}
}

func TestParseReviewPRArgs(t *testing.T) {
	h := strings.Repeat("a", 40)
	n, post, head, args, err := parseReviewPRArgs([]string{"7", "--model", "opus"})
	if err != nil || n != 7 || post || head != "" || args != "--model opus" {
		t.Errorf("start = %d %v %q %q %v", n, post, head, args, err)
	}
	n, post, head, args, err = parseReviewPRArgs([]string{"7"})
	if err != nil || n != 7 || post || head != "" || args != "" {
		t.Errorf("bare = %d %v %q %q %v", n, post, head, args, err)
	}
	n, post, head, _, err = parseReviewPRArgs([]string{"7", "post"})
	if err != nil || n != 7 || !post || head != "" {
		t.Errorf("post = %d %v %q %v", n, post, head, err)
	}
	n, post, head, _, err = parseReviewPRArgs([]string{"12", "post", h})
	if err != nil || n != 12 || !post || head != h {
		t.Errorf("post head = %d %v %q %v", n, post, head, err)
	}
	for _, bad := range [][]string{{}, {"x"}, {"0"}, {"-1"}, {"07"}, {"7", "post", "abc"}, {"7", "post", h, "more"}} {
		if _, _, _, _, err := parseReviewPRArgs(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// The command is dispatched and listed, and the workspace fills every seam.
func TestReviewPRCommandIsWired(t *testing.T) {
	c, ok := lookupRyshCommand("review")
	if !ok || !strings.Contains(strings.Join(c.help, ""), "##review pr <n>") {
		t.Fatalf("##review help does not list ##review pr <n>")
	}
	w := &WorkspaceActor{}
	w.cfg.RyshDir = t.TempDir()
	r := w.reviewPRRunFor("pane-1", "/repo")
	if r.ryshDir != w.cfg.RyshDir || r.repoDir != "/repo" {
		t.Fatalf("run dirs = %q %q", r.ryshDir, r.repoDir)
	}
	if r.gitHub == nil || r.planCheck == nil || r.newSession == nil || r.prompt == nil || r.stagePrompt == nil ||
		r.exec == nil || r.mark == nil || r.transcript == nil {
		t.Fatalf("a seam is not filled: %+v", r)
	}
}
