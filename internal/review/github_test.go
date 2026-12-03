// SPDX-License-Identifier: Apache-2.0

package review

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// SC-C2: the PR/checks/merge reads and the one merge write, against a fake
// GitHub on loopback. The token is fakeToken; the real names are unset.

const (
	headSHA = "1111111111111111111111111111111111111111"
	baseSHA = "2222222222222222222222222222222222222222"
)

type ghRoute struct {
	status int
	body   string
}

// fakeMergeGitHub answers by "METHOD path" (query ignored, except page for
// check-runs: "GET path?page=N" first).
type fakeMergeGitHub struct {
	mu     sync.Mutex
	routes map[string]ghRoute
	calls  []string
	auth   []string
	bodies []string
	srv    *httptest.Server
}

func newFakeMergeGitHub(t *testing.T) *fakeMergeGitHub {
	f := &fakeMergeGitHub{routes: map[string]ghRoute{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		key := r.Method + " " + r.URL.Path
		f.mu.Lock()
		f.calls, f.auth, f.bodies = append(f.calls, key), append(f.auth, r.Header.Get("Authorization")), append(f.bodies, string(body))
		rt, ok := f.routes[key+"?page="+r.URL.Query().Get("page")]
		if !ok {
			rt, ok = f.routes[key]
		}
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(rt.status)
		_, _ = io.WriteString(w, rt.body)
	}))
	t.Cleanup(f.srv.Close)
	clearTokens(t)
	t.Setenv("RYSH_GITHUB_API_URL", f.srv.URL)
	t.Setenv("RYSH_GITHUB_TOKEN", fakeToken)
	return f
}

func (f *fakeMergeGitHub) set(key string, status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[key] = ghRoute{status, body}
}

func (f *fakeMergeGitHub) called(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == key {
			n++
		}
	}
	return n
}

const repoPath = "/repos/acme/widgets"

func prBody(state, mergeableState string, mergeable *bool, draft bool) string {
	b, _ := json.Marshal(map[string]any{
		"number": 7, "html_url": "https://127.0.0.1/acme/widgets/pull/7", "state": state, "draft": draft,
		"merged": false, "mergeable": mergeable, "mergeable_state": mergeableState,
		"head": map[string]string{"sha": headSHA}, "base": map[string]string{"ref": "main", "sha": baseSHA},
	})
	return string(b)
}

func boolp(b bool) *bool { return &b }

// openPR sets an open, clean PR #7 with one passing check and no statuses.
func (f *fakeMergeGitHub) openPR() {
	f.set("GET "+repoPath+"/pulls/7", 200, prBody("open", "clean", boolp(true), false))
	f.set("GET "+repoPath+"/compare/"+baseSHA+"..."+headSHA, 200, `{"behind_by":0}`)
	f.set("GET "+repoPath+"/commits/"+headSHA+"/check-runs", 200, `{"total_count":1,"check_runs":[{"name":"test","status":"completed","conclusion":"success","html_url":"https://127.0.0.1/acme/widgets/runs/1","completed_at":"2026-11-19T10:00:00Z"}]}`)
	f.set("GET "+repoPath+"/commits/"+headSHA+"/status", 200, `{"total_count":0,"statuses":[]}`)
}

func newTestGitHub(t *testing.T) *GitHub {
	t.Helper()
	g, err := NewGitHub("acme", "widgets")
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestNewGitHubWithoutATokenIsNoToken(t *testing.T) {
	clearTokens(t)
	if _, err := NewGitHub("acme", "widgets"); !errors.Is(err, ErrNoToken) {
		t.Fatalf("err = %v, want no_token", err)
	}
}

func TestPRReadMapsGitHubsMergeableState(t *testing.T) {
	f := newFakeMergeGitHub(t)
	f.openPR()
	g := newTestGitHub(t)
	cases := []struct {
		state     string
		mergeable *bool
		want      string
	}{
		{"clean", boolp(true), "clean"},
		{"unstable", boolp(true), "clean"},
		{"has_hooks", boolp(true), "clean"},
		{"clean", nil, "unknown"},
		{"dirty", boolp(false), "conflict"},
		{"blocked", boolp(true), "blocked"},
		{"behind", boolp(true), "blocked"},
		{"unknown", nil, "unknown"},
		{"", nil, "unknown"},
		{"something-new", boolp(true), "unknown"},
	}
	for _, c := range cases {
		f.set("GET "+repoPath+"/pulls/7", 200, prBody("open", c.state, c.mergeable, false))
		pr, err := g.PR(context.Background(), 7)
		if err != nil {
			t.Fatal(err)
		}
		if pr.Mergeable != c.want {
			t.Errorf("mergeable_state %q / %v -> %q, want %q", c.state, c.mergeable, pr.Mergeable, c.want)
		}
	}
	if got := f.auth[0]; got != "Bearer "+fakeToken {
		t.Fatal("the token was not sent as the Authorization header")
	}
}

func TestPRReadStateBehindAndLinks(t *testing.T) {
	f := newFakeMergeGitHub(t)
	f.openPR()
	f.set("GET "+repoPath+"/compare/"+baseSHA+"..."+headSHA, 200, `{"behind_by":3}`)
	g := newTestGitHub(t)
	pr, err := g.PR(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if pr.State != "open" || pr.HeadSHA != headSHA || pr.Base != "main" || pr.BehindBy != 3 || !pr.BehindKnown {
		t.Fatalf("pr = %+v", pr)
	}
	// The fake's link is https://127.0.0.1/..., and the API is
	// http://127.0.0.1:<port>: the same host, so it is kept.
	if pr.HTMLURL != "https://127.0.0.1/acme/widgets/pull/7" {
		t.Fatalf("an on-host link was dropped: %q", pr.HTMLURL)
	}
	// A link off the API's host is dropped.
	b := strings.Replace(prBody("closed", "clean", boolp(true), false), "https://127.0.0.1/", "https://evil.example/", 1)
	b = strings.Replace(b, `"merged":false`, `"merged":true`, 1)
	f.set("GET "+repoPath+"/pulls/7", 200, b)
	pr, err = g.PR(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if pr.HTMLURL != "" || pr.State != "merged" {
		t.Fatalf("off-host link kept or merged state lost: %+v", pr)
	}
	// The compare read failing leaves behind unknown, not 0-and-known.
	f.set("GET "+repoPath+"/compare/"+baseSHA+"..."+headSHA, 500, `{"message":"boom"}`)
	if pr, _ = g.PR(context.Background(), 7); pr.BehindKnown {
		t.Fatal("a failed compare must leave behind_by unknown")
	}
}

func TestPRReadErrors(t *testing.T) {
	f := newFakeMergeGitHub(t)
	g := newTestGitHub(t)
	if _, err := g.PR(context.Background(), 7); !errors.Is(err, ErrNoPR) {
		t.Fatalf("404 -> %v, want no_pr", err)
	}
	f.set("GET "+repoPath+"/pulls/7", 500, `{"message":"secret-ish body detail\nsecond line","documentation_url":"x"}`)
	_, err := g.PR(context.Background(), 7)
	if !errors.Is(err, ErrGitHub) || !strings.Contains(err.Error(), "500") || strings.Contains(err.Error(), "\n") || strings.Contains(err.Error(), "documentation_url") {
		t.Fatalf("500 -> %v", err)
	}
	// A redirect is not followed (the token would go with it).
	f.set("GET "+repoPath+"/pulls/7", 302, `{}`)
	if _, err := g.PR(context.Background(), 7); !errors.Is(err, ErrGitHub) {
		t.Fatalf("302 -> %v", err)
	}
	// A reply that is not the PR asked for is not trusted.
	f.set("GET "+repoPath+"/pulls/7", 200, strings.Replace(prBody("open", "clean", boolp(true), false), `"number":7`, `"number":8`, 1))
	if _, err := g.PR(context.Background(), 7); !errors.Is(err, ErrGitHub) {
		t.Fatalf("wrong number -> %v", err)
	}
}

func TestFindPRByBranch(t *testing.T) {
	f := newFakeMergeGitHub(t)
	g := newTestGitHub(t)
	f.set("GET "+repoPath+"/pulls", 200, `[]`)
	if n, err := g.FindPR(context.Background(), "feat"); err != nil || n != 0 {
		t.Fatalf("none: %d %v", n, err)
	}
	f.set("GET "+repoPath+"/pulls", 200, `[{"number":9}]`)
	if n, err := g.FindPR(context.Background(), "feat"); err != nil || n != 9 {
		t.Fatalf("found: %d %v", n, err)
	}
}

func TestChecksFoldRunsAndStatuses(t *testing.T) {
	f := newFakeMergeGitHub(t)
	f.openPR()
	f.set("GET "+repoPath+"/commits/"+headSHA+"/check-runs", 200, `{"total_count":7,"check_runs":[
		{"name":"a","status":"completed","conclusion":"success"},
		{"name":"b","status":"completed","conclusion":"failure"},
		{"name":"c","status":"completed","conclusion":"timed_out"},
		{"name":"d","status":"in_progress"},
		{"name":"e","status":"queued"},
		{"name":"f","status":"completed","conclusion":"skipped"},
		{"name":"g","status":"completed","conclusion":"cancelled"}]}`)
	f.set("GET "+repoPath+"/commits/"+headSHA+"/status", 200, `{"total_count":2,"statuses":[{"context":"ci/x","state":"pending"},{"context":"ci/y","state":"error","target_url":"https://evil.example/y"}]}`)
	cs, err := newTestGitHub(t).Checks(context.Background(), headSHA)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"a": "success", "b": "failure", "c": "failure", "d": "running", "e": "queued", "f": "skipped", "g": "cancelled", "ci/x": "running", "ci/y": "failure"}
	if len(cs.List) != len(want) {
		t.Fatalf("checks = %+v", cs.List)
	}
	for _, c := range cs.List {
		if want[c.Name] != c.State {
			t.Errorf("%s = %s, want %s", c.Name, c.State, want[c.Name])
		}
		if c.Name == "ci/y" && c.HTMLURL != "" {
			t.Error("an off-host status link was kept")
		}
	}
	if s := cs.Summary; s.Total != 9 || s.Pass != 2 || s.Pending != 3 || s.Fail != 4 {
		t.Fatalf("summary = %+v", s)
	}
	if cs.Capped {
		t.Fatal("not capped")
	}
}

func TestChecksPageAndCap(t *testing.T) {
	f := newFakeMergeGitHub(t)
	f.openPR()
	page := func(n int) string {
		var runs []string
		for i := 0; i < n; i++ {
			runs = append(runs, `{"name":"r","status":"completed","conclusion":"success"}`)
		}
		return `{"total_count":400,"check_runs":[` + strings.Join(runs, ",") + `]}`
	}
	for p := 1; p <= 4; p++ {
		f.set("GET "+repoPath+"/commits/"+headSHA+"/check-runs?page="+string(rune('0'+p)), 200, page(100))
	}
	cs, err := newTestGitHub(t).Checks(context.Background(), headSHA)
	if err != nil {
		t.Fatal(err)
	}
	if !cs.Capped || len(cs.List) != MaxChecks {
		t.Fatalf("capped=%v len=%d", cs.Capped, len(cs.List))
	}
	if f.called("GET "+repoPath+"/commits/"+headSHA+"/check-runs") != 3 {
		t.Fatalf("pages read = %d, want 3", f.called("GET "+repoPath+"/commits/"+headSHA+"/check-runs"))
	}
}

func TestChecksReadFailureIsAnError(t *testing.T) {
	f := newFakeMergeGitHub(t)
	f.openPR()
	f.set("GET "+repoPath+"/commits/"+headSHA+"/status", 500, `{"message":"x"}`)
	if _, err := newTestGitHub(t).Checks(context.Background(), headSHA); !errors.Is(err, ErrGitHub) {
		t.Fatalf("err = %v", err)
	}
}

func TestMergeSendsThePlannedSHAOnce(t *testing.T) {
	f := newFakeMergeGitHub(t)
	f.set("PUT "+repoPath+"/pulls/7/merge", 200, `{"sha":"3333333333333333333333333333333333333333","merged":true}`)
	g := newTestGitHub(t)
	sha, err := g.Merge(context.Background(), 7, headSHA, "squash")
	if err != nil || sha != "3333333333333333333333333333333333333333" {
		t.Fatalf("merge: %s %v", sha, err)
	}
	var body map[string]string
	_ = json.Unmarshal([]byte(f.bodies[len(f.bodies)-1]), &body)
	if body["sha"] != headSHA || body["merge_method"] != "squash" || len(body) != 2 {
		t.Fatalf("PUT body = %v", body)
	}
	// 409: the head moved between the gate and the write. One call, no retry.
	f.set("PUT "+repoPath+"/pulls/7/merge", 409, `{"message":"Head branch was modified. Review and try the merge again."}`)
	if _, err := g.Merge(context.Background(), 7, headSHA, "squash"); !errors.Is(err, ErrGitHub) || !strings.Contains(err.Error(), "409") {
		t.Fatalf("409 -> %v", err)
	}
	if n := f.called("PUT " + repoPath + "/pulls/7/merge"); n != 2 {
		t.Fatalf("PUT calls = %d, want 2 (one per Merge)", n)
	}
	for _, bad := range []struct{ sha, method string }{{"short", "squash"}, {headSHA, "fastforward"}} {
		if _, err := g.Merge(context.Background(), 7, bad.sha, bad.method); err == nil {
			t.Errorf("Merge(%q, %q) accepted", bad.sha, bad.method)
		}
	}
	if n := f.called("PUT " + repoPath + "/pulls/7/merge"); n != 2 {
		t.Fatal("a bad request reached GitHub")
	}
}
