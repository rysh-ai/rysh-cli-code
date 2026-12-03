// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
)

// rysh Sandboxes spec at rysh-server dev f1cac5f5 (D18/D19, boat-api B8): resume re-sends the
// environment (a stopped sandbox keeps no secrets), list can include deleted sandboxes.

func TestParseSandboxResumeEnvironmentAndListDeleted(t *testing.T) {
	a, err := parseSandboxArgs([]string{"sandbox", "resume", "423b54f6fd36fa94", "--environment", "node", "--version", "2",
		"--env", "A=1", "--secret", "NPM_TOKEN", "--secret", "DEPLOY_KEY:.ssh/deploy"})
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != "423b54f6fd36fa94" || a.Environment != "node" || a.Version != 2 || !reflect.DeepEqual(a.EnvVars, []string{"A=1"}) ||
		!reflect.DeepEqual(a.SecretNames, []string{"NPM_TOKEN", "DEPLOY_KEY:.ssh/deploy"}) {
		t.Fatalf("parsed %+v", a)
	}
	if a, err = parseSandboxArgs([]string{"sandbox", "ls", "--include-deleted"}); err != nil || !a.IncludeDeleted {
		t.Fatalf("list --include-deleted = %+v %v", a, err)
	}
	for _, bad := range [][]string{
		{"sandbox", "resume", "423b54f6fd36fa94", "--allow", "registry.npmjs.org:443"}, // egress is not settable on resume
		{"sandbox", "stop", "423b54f6fd36fa94", "--env", "A=1"},
		{"sandbox", "get", "423b54f6fd36fa94", "--include-deleted"},
		{"sandbox", "create", "--version", "2"},
	} {
		if _, err := parseSandboxArgs(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestSandboxResumeSendsTheEnvironmentAndListAsksForDeleted(t *testing.T) {
	const key = "test-only-not-a-credential"
	const secretVal = "test-only-secret-value"
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, r.Method+" "+strings.TrimPrefix(r.URL.Path, "/api/v1/workspaces/ws1/sandboxes")+" "+r.URL.RawQuery+" "+string(bytes.TrimSpace(b)))
		if r.Method == "GET" {
			_, _ = io.WriteString(w, `{"sandboxes":[{"id":"423b54f6fd36fa94","state":"deleted","size":"legacy"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"423b54f6fd36fa94","state":"running","size":"default"}`)
	}))
	defer srv.Close()
	c := &hosted.Client{Conn: hosted.Conn{URL: srv.URL, APIKey: key, WorkspaceID: "ws1"}}
	t.Setenv("NPM_TOKEN", secretVal)
	var out, errb bytes.Buffer
	run := func(args ...string) {
		t.Helper()
		a, err := parseSandboxArgs(append([]string{"sandbox"}, args...))
		if err != nil {
			t.Fatal(err)
		}
		if code, err := sandboxDo(context.Background(), c, a, nil, &out, &errb); code != 0 || err != nil {
			t.Fatalf("%v = %d %v", args, code, err)
		}
	}
	run("resume", "423b54f6fd36fa94")
	run("resume", "423b54f6fd36fa94", "--environment", "node", "--version", "2", "--env", "A=1", "--secret", "NPM_TOKEN:.npmrc")
	run("list")
	run("list", "--include-deleted")
	want := []string{
		"POST /423b54f6fd36fa94/resume  ", // a plain resume sends no body
		`POST /423b54f6fd36fa94/resume  {"environment":"node","environment_version":2,"env":{"A":"1"},"secrets":[{"name":"NPM_TOKEN","value":"` + secretVal + `","path":".npmrc"}]}`,
		"GET   ",
		"GET  include_deleted=true ",
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(calls, "\n"), strings.Join(want, "\n"))
	}
	if strings.Contains(out.String()+errb.String(), secretVal) {
		t.Fatal("a secret value was printed")
	}
	if !strings.Contains(out.String(), "deleted") {
		t.Fatalf("list --include-deleted printed no deleted sandbox:\n%s", out.String())
	}
	// A named secret whose variable is unset: refused before any request.
	calls = nil
	a, _ := parseSandboxArgs([]string{"sandbox", "resume", "423b54f6fd36fa94", "--secret", "UNSET_TEST_ONLY_VAR"})
	if code, err := sandboxDo(context.Background(), c, a, nil, &out, &errb); code == 0 || err == nil || !strings.Contains(err.Error(), "UNSET_TEST_ONLY_VAR") || len(calls) != 0 {
		t.Fatalf("unset secret = %d %v (requests: %d)", code, err, len(calls))
	}
}
