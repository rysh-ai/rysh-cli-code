// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// C1-SUB (root out/boat-core-c1-sub-design.md, security-lead ledger 485): the
// customer signs in to Claude Code inside the sandbox with claude's own
// /login. The CLI only asks for the bool and names the claude agent; it never
// takes, reads or sends a credential.

func signinServer(t *testing.T, body *string, view string) *hosted.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		*body = string(b)
		if r.Method == "POST" {
			w.WriteHeader(201)
		}
		_, _ = io.WriteString(w, view)
	}))
	t.Cleanup(srv.Close)
	return &hosted.Client{Conn: hosted.Conn{URL: srv.URL, APIKey: "test-only-not-a-credential", WorkspaceID: "ws1"}}
}

func TestSandboxCreateClaudeSigninSendsTheBoolAndTheAgent(t *testing.T) {
	var body string
	c := signinServer(t, &body, `{"id":"423b54f6fd36fa94","state":"running","size":"default","claude_signin":true,"agents":["claude"]}`)
	pub := filepath.Join(t.TempDir(), "k.pub")
	if err := os.WriteFile(pub, []byte("ssh-ed25519 AAAAtestonly e7@invalid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := parseSandboxArgs([]string{"sandbox", "create", "--claude-signin", "--ssh-key", pub})
	if err != nil || !a.ClaudeSignin {
		t.Fatalf("parse: %+v %v", a, err)
	}
	var out, errb bytes.Buffer
	if code, err := sandboxDo(context.Background(), c, a, nil, &out, &errb); code != 0 || err != nil {
		t.Fatalf("create = %d %v", code, err)
	}
	if !strings.Contains(body, `"claude_signin":true`) || !strings.Contains(body, `"agents":["claude"]`) {
		t.Fatalf("body: %s", body)
	}
	if !strings.Contains(out.String(), "claude sign-in: in guest") {
		t.Fatalf("create line: %q", out.String())
	}
	steps := errb.String()
	for _, want := range []string{"rysh sandbox ssh 423b54f6fd36fa94", "/login", "never reads", "before you share"} {
		if !strings.Contains(steps, want) {
			t.Errorf("sign-in steps have no %q:\n%s", want, steps)
		}
	}

	// No ssh key: the steps name the web terminal, never an ssh line that cannot work.
	out, errb = bytes.Buffer{}, bytes.Buffer{}
	a, _ = parseSandboxArgs([]string{"sandbox", "create", "--claude-signin"})
	if code, err := sandboxDo(context.Background(), c, a, nil, &out, &errb); code != 0 || err != nil {
		t.Fatalf("create = %d %v", code, err)
	}
	if steps := errb.String(); strings.Contains(steps, "rysh sandbox ssh") || !strings.Contains(steps, "web app") || !strings.Contains(steps, "/login") {
		t.Fatalf("no-key steps:\n%s", steps)
	}

	// Without the flag: neither field is sent, no steps.
	body, out, errb = "", bytes.Buffer{}, bytes.Buffer{}
	c = signinServer(t, &body, `{"id":"423b54f6fd36fa94","state":"running","size":"default"}`)
	a, _ = parseSandboxArgs([]string{"sandbox", "create"})
	if code, err := sandboxDo(context.Background(), c, a, nil, &out, &errb); code != 0 || err != nil {
		t.Fatalf("plain create = %d %v", code, err)
	}
	if strings.Contains(body, "claude_signin") || strings.Contains(body, "agents") ||
		strings.Contains(out.String()+errb.String(), "sign-in") {
		t.Fatalf("a plain create carries C1-SUB: body %s out %q err %q", body, out.String(), errb.String())
	}
}

func TestSandboxListAndGetShowTheSignin(t *testing.T) {
	var body string
	c := signinServer(t, &body, `{"sandboxes":[{"id":"aaaa0000aaaa0000","state":"running","size":"default","claude_signin":true},{"id":"bbbb0000bbbb0000","state":"running","size":"default"}]}`)
	var out bytes.Buffer
	if code, err := sandboxDo(context.Background(), c, sandboxArgs{Sub: "list"}, nil, &out, io.Discard); code != 0 || err != nil {
		t.Fatalf("list = %d %v", code, err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "claude sign-in: in guest") || strings.Contains(lines[1], "sign-in") {
		t.Fatalf("list:\n%s", out.String())
	}
	out.Reset()
	c = signinServer(t, &body, `{"id":"aaaa0000aaaa0000","state":"running","size":"default","claude_signin":true}`)
	if code, err := sandboxDo(context.Background(), c, sandboxArgs{Sub: "get", ID: "aaaa0000aaaa0000"}, nil, &out, io.Discard); code != 0 || err != nil ||
		!strings.Contains(out.String(), "claude sign-in: in guest") {
		t.Fatalf("get = %d %v %q", code, err, out.String())
	}
}

func TestSandboxClaudeSigninIsCreateOnly(t *testing.T) {
	for _, args := range [][]string{
		{"sandbox", "resume", "aaaa", "--claude-signin"},
		{"sandbox", "list", "--claude-signin"},
		{"sandbox", "exec", "aaaa", "--claude-signin", "--", "true"},
	} {
		if _, err := parseSandboxArgs(args); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
}

// Claims (C1-SUB terms, 16:56Z): no "24/7 on your subscription" wording, and
// no CLI path reads Claude Code's credential store.
func TestSandboxClaudeSigninWording(t *testing.T) {
	wintest.NeedRepoFile(t, filepath.Join(".", "sandbox_cmd.go"))
	src, err := os.ReadFile(filepath.Join(".", "sandbox_cmd.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"24/7", "credentials.json", "CLAUDE_CODE_OAUTH"} {
		if strings.Contains(string(src)+claudeSigninSteps("x", true)+claudeSigninSteps("x", false), bad) {
			t.Errorf("sandbox_cmd.go says %q", bad)
		}
	}
}
