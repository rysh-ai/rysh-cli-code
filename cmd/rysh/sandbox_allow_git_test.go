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

// ALLOW-GIT: --allow-git github is the two hosts a public clone needs
// (qa DN-1: github.com:443 + codeload.github.com:443), port 443 only.
func TestParseSandboxCreateAllowGitGitHub(t *testing.T) {
	a, err := parseSandboxArgs([]string{"sandbox", "create", "--allow-git", "github"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"github.com:443", "codeload.github.com:443"}; !reflect.DeepEqual(a.Allow, want) {
		t.Fatalf("Allow = %q, want %q", a.Allow, want)
	}
	// With --allow: the user's hosts first, a preset host already listed is not added twice.
	a, err = parseSandboxArgs([]string{"sandbox", "create", "--allow", "registry.npmjs.org:443",
		"--allow", "github.com:443", "--allow-git=github"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"registry.npmjs.org:443", "github.com:443", "codeload.github.com:443"}; !reflect.DeepEqual(a.Allow, want) {
		t.Fatalf("Allow = %q, want %q", a.Allow, want)
	}
}

func TestParseSandboxAllowGitRefusals(t *testing.T) {
	for _, bad := range [][]string{
		{"sandbox", "create", "--allow-git"},                               // no preset
		{"sandbox", "create", "--allow-git", "gitlab"},                     // unknown preset
		{"sandbox", "create", "--allow-git", "github.com"},                 // a host is not a preset
		{"sandbox", "resume", "423b54f6fd36fa94", "--allow-git", "github"}, // egress is not settable on resume
		{"sandbox", "list", "--allow-git", "github"},
	} {
		if _, err := parseSandboxArgs(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	_, err := parseSandboxArgs([]string{"sandbox", "create", "--allow-git", "gitlab"})
	if err == nil || !strings.Contains(err.Error(), "github") {
		t.Fatalf("unknown preset error %v does not name the known preset", err)
	}
}

func TestSandboxCreateAllowGitSendsAnAllowlistOfTheTwoHosts(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.WriteHeader(201)
		_, _ = io.WriteString(w, `{"id":"423b54f6fd36fa94","state":"running","size":"default"}`)
	}))
	defer srv.Close()
	c := &hosted.Client{Conn: hosted.Conn{URL: srv.URL, APIKey: "test-only-not-a-credential", WorkspaceID: "ws1"}}
	a, err := parseSandboxArgs([]string{"sandbox", "create", "--allow-git", "github"})
	if err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code, err := sandboxDo(context.Background(), c, a, nil, &out, &errb); code != 0 || err != nil {
		t.Fatalf("create = %d %v", code, err)
	}
	want := `"egress":{"mode":"allowlist","rules":[{"host":"github.com","ports":[443]},{"host":"codeload.github.com","ports":[443]}]}`
	if !strings.Contains(body, want) {
		t.Fatalf("body has no %s:\n%s", want, body)
	}
}

// security-lead AG-1: every preset entry is a valid --allow line.
func TestAllowGitPresetsAreValidAllowLines(t *testing.T) {
	for name, hosts := range allowGitPresets {
		if len(hosts) == 0 {
			t.Errorf("preset %s is empty", name)
		}
		for _, h := range hosts {
			if _, err := parseAllow(h); err != nil {
				t.Errorf("preset %s: %v", name, err)
			}
		}
	}
}
