// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
	"github.com/rysh-ai/rysh-cli-code/internal/review"
)

// SC-C2 through the service: a pane whose worktree is on acme/widgets (a
// local bare origin, a fake GitHub on loopback), PR #7 at the pane's HEAD.

type fakeGH struct {
	mu     sync.Mutex
	head   string
	merges int
	srv    *httptest.Server
}

func newFakeGH(t *testing.T, head string) *fakeGH {
	f := &fakeGH{head: head}
	base := strings.Repeat("2", 40)
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		p := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/repos/acme/widgets")
		switch {
		case p == "GET /pulls/7":
			b, _ := json.Marshal(map[string]any{"number": 7, "state": "open", "mergeable": true, "mergeable_state": "clean",
				"head": map[string]string{"sha": f.head}, "base": map[string]string{"ref": "main", "sha": base}})
			_, _ = w.Write(b)
		case p == "GET /pulls":
			_, _ = io.WriteString(w, `[{"number":7}]`)
		case strings.HasPrefix(p, "GET /compare/"):
			_, _ = io.WriteString(w, `{"behind_by":0}`)
		case strings.HasSuffix(p, "/check-runs"):
			_, _ = io.WriteString(w, `{"total_count":1,"check_runs":[{"name":"test","status":"completed","conclusion":"success"}]}`)
		case strings.HasSuffix(p, "/status"):
			_, _ = io.WriteString(w, `{"total_count":0,"statuses":[]}`)
		case p == "PUT /pulls/7/merge":
			f.merges++
			_, _ = io.WriteString(w, `{"sha":"`+strings.Repeat("3", 40)+`","merged":true}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	}))
	t.Cleanup(f.srv.Close)
	for _, n := range review.TokenNames {
		t.Setenv(n, "")
		os.Unsetenv(n)
	}
	t.Setenv("RYSH_GITHUB_API_URL", f.srv.URL)
	t.Setenv("RYSH_GITHUB_TOKEN", "fake-review-token-for-tests")
	return f
}

func mergePane(t *testing.T) (*reviewService, domain.PaneSnapshot, *fakeGH) {
	dir := reviewRepo(t)
	run := func(d string, args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = d
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run(dir, "commit", "-q", "-am", "agent")
	bare := filepath.Join(t.TempDir(), "acme", "widgets.git")
	_ = os.MkdirAll(bare, 0o755)
	run(bare, "init", "-q", "--bare")
	run(dir, "remote", "add", "origin", bare)
	run(dir, "push", "-q", "origin", "main")
	run(dir, "fetch", "-q", "origin")
	gh := newFakeGH(t, run(dir, "rev-parse", "HEAD"))
	kv := newPaneMetaMemKV()
	stamped := map[string]string{}
	svc := &reviewService{
		store:      review.NewStore(kv),
		records:    review.NewRecords(kv),
		mergeRules: func() policy.MergeRules { return policy.Load(t.TempDir()).MergeRules() },
		stampMeta:  func(_, k, v string) { stamped[k] = v },
	}
	snap := domain.PaneSnapshot{ID: "pane-1", Meta: map[string]string{metaAgentCwd: dir, reviewMetaBase: "origin/main"}}
	return svc, snap, gh
}

func TestMergeThroughTheService(t *testing.T) {
	svc, snap, gh := mergePane(t)
	ctx := context.Background()

	st, err := svc.webRead(ctx, "pr_status", reviewParams{PaneID: "pane-1"}, &snap)
	if err != nil {
		t.Fatal(err)
	}
	if s := st.(review.PRStatus); s.PR == nil || s.PR.Number != 7 || s.ChecksSummary.Pass != 1 {
		t.Fatalf("pr_status = %+v", s)
	}

	// A blocking todo closes the gate.
	res, err := svc.webWrite(ctx, "comment_add", reviewParams{PaneID: "pane-1", Body: "add the test", Blocking: true}, &snap)
	if err != nil {
		t.Fatal(err)
	}
	todo := res.(review.Comment)
	pl, err := svc.webRead(ctx, "merge_plan", reviewParams{PaneID: "pane-1", Method: "squash"}, &snap)
	if err != nil {
		t.Fatal(err)
	}
	plan := pl.(review.MergePlan)
	if plan.Gate.OK {
		t.Fatalf("an open todo left the gate open: %+v", plan.Gate)
	}
	if _, err := svc.webWrite(ctx, "merge_approve", reviewParams{PaneID: "pane-1", Method: "squash", PlanToken: plan.Token}, &snap); err == nil || review.Code(err) != "gate_closed" {
		t.Fatalf("closed gate approve: %v", err)
	}

	// Resolved: the gate opens, the merge goes through and is recorded.
	if _, err := svc.webWrite(ctx, "comment_state", reviewParams{PaneID: "pane-1", ID: todo.ID, State: "resolved"}, &snap); err != nil {
		t.Fatal(err)
	}
	pl, _ = svc.webRead(ctx, "merge_plan", reviewParams{PaneID: "pane-1", Method: "squash"}, &snap)
	plan = pl.(review.MergePlan)
	if !plan.Gate.OK {
		t.Fatalf("gate = %+v", plan.Gate)
	}
	out, err := svc.webWrite(ctx, "merge_approve", reviewParams{PaneID: "pane-1", Method: "squash", PlanToken: plan.Token}, &snap)
	if err != nil {
		t.Fatal(err)
	}
	if r := out.(review.MergeResult); !r.Merged || r.RecordID == "" || gh.merges != 1 {
		t.Fatalf("merge = %+v (merges %d)", r, gh.merges)
	}
	recs, err := svc.webRead(ctx, "merge_records", reviewParams{PaneID: "pane-1"}, &snap)
	if err != nil {
		t.Fatal(err)
	}
	rs := recs.(map[string]any)["records"].([]review.MergeRecord)
	if len(rs) != 2 || rs[0].Result != "merged" || rs[1].Result != "refused" || rs[0].By.Door != "app" {
		t.Fatalf("records = %+v", rs)
	}
	raw, _ := json.Marshal(rs)
	if strings.Contains(string(raw), "fake-review-token") || strings.Contains(string(raw), snap.Meta[metaAgentCwd]) {
		t.Fatal("a record holds the token or a local path")
	}
}

func TestMergeWithAnUnreadablePolicyIsClosed(t *testing.T) {
	svc, snap, gh := mergePane(t)
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, policy.FileName), []byte("merge:\n  bogus: true\n"), 0o600)
	svc.mergeRules = func() policy.MergeRules { return policy.Load(dir).MergeRules() }
	ctx := context.Background()
	pl, err := svc.webRead(ctx, "merge_plan", reviewParams{PaneID: "pane-1", Method: "merge"}, &snap)
	if err != nil {
		t.Fatal(err)
	}
	plan := pl.(review.MergePlan)
	if plan.Gate.OK || plan.Gate.Reasons[0].Code != "policy_unreadable" {
		t.Fatalf("gate = %+v", plan.Gate)
	}
	if _, err := svc.webWrite(ctx, "merge_approve", reviewParams{PaneID: "pane-1", Method: "merge", PlanToken: plan.Token}, &snap); err == nil || gh.merges != 0 {
		t.Fatalf("unreadable policy merged: %v", err)
	}
}

func TestMergeOpsAreOnTheWebDoor(t *testing.T) {
	for _, op := range []string{"pr_status", "pr_conflicts", "conflict_send", "merge_plan", "merge_approve", "merge_records"} {
		if !reviewWSOps[op] {
			t.Errorf("%s is not a review door op", op)
		}
	}
	for _, op := range []string{"conflict_send", "merge_approve"} {
		if !reviewWSWrites[op] {
			t.Errorf("%s is not a write", op)
		}
	}
	for _, op := range []string{"pr_status", "pr_conflicts", "merge_plan", "merge_records"} {
		if reviewWSWrites[op] {
			t.Errorf("%s is a write; it only reads", op)
		}
	}
}

// Ledger 504 M-2: a merge_approve from the session owner's login passes the
// same C2 gate as the app: no token, a token from another plan and a head
// that moved after the plan (gate_closed: head_moved) are refused and recorded; a fresh plan merges.
// Every record names the login door.
func TestRemoteMergeApprovePassesTheSameGate(t *testing.T) {
	svc, snap, gh := mergePane(t)
	ctx := context.Background()
	remote := func(token string) error {
		_, err := svc.webWrite(ctx, "merge_approve", reviewParams{PaneID: "pane-1", Method: "squash", PlanToken: token, Door: "login", Login: "halil"}, &snap)
		return err
	}
	plan := func() review.MergePlan {
		pl, err := svc.webRead(ctx, "merge_plan", reviewParams{PaneID: "pane-1", Method: "squash"}, &snap)
		if err != nil {
			t.Fatal(err)
		}
		return pl.(review.MergePlan)
	}
	if err := remote(""); review.Code(err) != "stale" {
		t.Fatalf("no token: %v", err)
	}
	if err := remote("not-the-plan"); review.Code(err) != "stale" {
		t.Fatalf("another token: %v", err)
	}
	p := plan()
	if !p.Gate.OK {
		t.Fatalf("gate = %+v", p.Gate)
	}
	gh.mu.Lock()
	head := gh.head
	gh.head = strings.Repeat("4", 40) // the head moves after the plan
	gh.mu.Unlock()
	if err := remote(p.Token); review.Code(err) != "gate_closed" || !strings.Contains(err.Error(), "head_moved") {
		t.Fatalf("moved head: %v", err)
	}
	gh.mu.Lock()
	gh.head = head
	gh.mu.Unlock()
	if gh.merges != 0 {
		t.Fatalf("a refused remote approve merged (%d)", gh.merges)
	}
	p = plan()
	if err := remote(p.Token); err != nil || gh.merges != 1 {
		t.Fatalf("fresh plan: %v (merges %d)", err, gh.merges)
	}
	recs, err := svc.webRead(ctx, "merge_records", reviewParams{PaneID: "pane-1"}, &snap)
	if err != nil {
		t.Fatal(err)
	}
	rs := recs.(map[string]any)["records"].([]review.MergeRecord)
	if len(rs) != 4 || rs[0].Result != "merged" {
		t.Fatalf("records = %+v", rs)
	}
	for _, r := range rs {
		if r.By.Door != "login" || r.By.Name != "halil" {
			t.Errorf("record %s by %+v, want the login door", r.Result, r.By)
		}
	}
}
