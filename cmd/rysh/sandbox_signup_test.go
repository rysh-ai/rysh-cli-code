// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
	"github.com/rysh-ai/rysh-cli-code/internal/productlogin"
)

// C13 agent self-signup, cli half (rr-order-154).
func TestParseSandboxSignupArgs(t *testing.T) {
	for _, c := range []struct {
		args []string
		want signupArgs
		bad  bool
	}{
		{args: []string{"--email", "a@example.com", "--agent-name", "bot"}, want: signupArgs{Email: "a@example.com", AgentName: "bot"}},
		{args: []string{"--email", "a@example.com", "--agent-name", "bot", "--json", "--no-wait", "--server", "https://x"}, want: signupArgs{Email: "a@example.com", AgentName: "bot", JSON: true, NoWait: true, Server: "https://x"}},
		{args: []string{"--poll", "s1"}, want: signupArgs{Poll: "s1"}},
		{args: []string{"--email", "a@example.com"}, bad: true},
		{args: []string{"--agent-name", "bot"}, bad: true},
		{args: []string{"--poll", "s1", "--email", "a@example.com"}, bad: true},
		{args: []string{"--poll", "../x"}, bad: true},
		{args: []string{}, bad: true},
		{args: []string{"--email", "a@example.com", "--agent-name", "bot", "extra"}, bad: true},
	} {
		got, err := parseSignupArgs(c.args)
		if c.bad {
			if err == nil {
				t.Errorf("%v: no error", c.args)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%v = %+v, %v; want %+v", c.args, got, err, c.want)
		}
	}
}

// fakeSignupServer answers pending `pendings` times, then complete once, then delivered.
func fakeSignupServer(t *testing.T, key, secret string, pendings int) *httptest.Server {
	t.Helper()
	polls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch r.URL.Path {
		case "/api/agent/signup":
			w.WriteHeader(202)
			_, _ = io.WriteString(w, `{"signup_id":"s1","poll_secret":"`+secret+`","poll_url":"/api/agent/signup/poll","interval":5,"expires_at":"`+time.Now().Add(30*time.Minute).UTC().Format(time.RFC3339)+`"}`)
		case "/api/agent/signup/poll":
			if body["poll_secret"] != secret {
				w.WriteHeader(404)
				return
			}
			polls++
			switch {
			case polls <= pendings:
				_, _ = io.WriteString(w, `{"status":"pending"}`)
			case polls == pendings+1:
				_, _ = io.WriteString(w, `{"status":"complete","workspace_id":"ws9","key_preset":"sandbox-ci","api_key":"`+key+`","trial_unit_seconds":3600}`)
			default:
				_, _ = io.WriteString(w, `{"status":"delivered","workspace_id":"ws9"}`)
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func noSleep(context.Context, time.Duration) error { return nil }

func TestSandboxSignupWaitsStoresKeyOnce(t *testing.T) {
	const key, secret = "rysh_test_only_not_a_credential", "ps-test-only-not-a-credential"
	for _, asJSON := range []bool{false, true} {
		dir := t.TempDir()
		t.Setenv("RYSH_SANDBOX_DIR", dir)
		srv := fakeSignupServer(t, key, secret, 2)
		var out, errb bytes.Buffer
		code, err := sandboxSignup(context.Background(), signupArgs{Email: "a@example.com", AgentName: "bot", Server: srv.URL, JSON: asJSON}, "", "", nil, noSleep, &out, &errb)
		if err != nil || code != 0 {
			t.Fatalf("json=%v: %d %v (%s)", asJSON, code, err, errb.String())
		}
		kf := filepath.Join(dir, "agent-signup", "ws9.key")
		if runtime.GOOS == "windows" {
			if err := privfile.Check(kf); err != nil {
				t.Fatalf("key file not owner-only: %v", err)
			}
		} else {
			fi, err := os.Stat(kf)
			if err != nil || fi.Mode().Perm() != 0o600 {
				t.Fatalf("key file: %v %v", fi, err)
			}
		}
		if b, _ := os.ReadFile(kf); strings.TrimSpace(string(b)) != key {
			t.Fatal("key file does not hold the key")
		}
		if n := strings.Count(out.String(), key); (asJSON && n != 1) || (!asJSON && n != 0) {
			t.Fatalf("json=%v: key appears %d times on stdout", asJSON, n)
		}
		if strings.Contains(errb.String(), key) || strings.Contains(out.String()+errb.String(), secret) {
			t.Fatalf("json=%v: a secret reached the output", asJSON)
		}
		named := kf // in JSON a Windows path's backslashes are escaped
		if asJSON {
			q, _ := json.Marshal(kf)
			named = strings.Trim(string(q), `"`)
		}
		if !strings.Contains(out.String(), named) || !strings.Contains(out.String(), "ws9") {
			t.Fatalf("json=%v: output does not name the workspace and key file: %q", asJSON, out.String())
		}
		if left, _ := filepath.Glob(filepath.Join(dir, "agent-signup", "*.json")); len(left) != 0 {
			t.Fatalf("pending state left behind: %v", left)
		}
	}
}

func TestSandboxSignupNoWaitThenPoll(t *testing.T) {
	const key, secret = "rysh_test_only_not_a_credential", "ps-test-only-not-a-credential"
	dir := t.TempDir()
	t.Setenv("RYSH_SANDBOX_DIR", dir)
	srv := fakeSignupServer(t, key, secret, 0)
	var out, errb bytes.Buffer
	if code, err := sandboxSignup(context.Background(), signupArgs{Email: "a@example.com", AgentName: "bot", Server: srv.URL, NoWait: true}, "", "", nil, noSleep, &out, &errb); err != nil || code != 0 {
		t.Fatalf("no-wait: %d %v", code, err)
	}
	st := filepath.Join(dir, "agent-signup", "s1.json")
	if runtime.GOOS == "windows" {
		if err := privfile.Check(st); err != nil {
			t.Fatalf("pending state not owner-only: %v", err)
		}
	} else {
		if fi, err := os.Stat(st); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("pending state: %v %v", fi, err)
		}
	}
	if strings.Contains(out.String()+errb.String(), secret) || !strings.Contains(out.String(), "--poll s1") {
		t.Fatalf("no-wait output: %q", out.String())
	}
	out.Reset()
	// --poll takes the server from the state file; the config URL is ignored.
	if code, err := sandboxSignup(context.Background(), signupArgs{Poll: "s1"}, "https://unused.invalid", "", nil, noSleep, &out, &errb); err != nil || code != 0 {
		t.Fatalf("poll: %d %v", code, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "agent-signup", "ws9.key")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(st); !os.IsNotExist(err) {
		t.Fatal("pending state not removed after complete")
	}
	if strings.Contains(out.String()+errb.String(), key) {
		t.Fatal("the key reached human output")
	}
}

func TestSandboxSignupDeliveredAndUnknown(t *testing.T) {
	const key, secret = "rysh_test_only_not_a_credential", "ps-test-only-not-a-credential"
	dir := t.TempDir()
	t.Setenv("RYSH_SANDBOX_DIR", dir)
	var out, errb bytes.Buffer
	if _, err := sandboxSignup(context.Background(), signupArgs{Poll: "nope"}, "", "", nil, noSleep, &out, &errb); err == nil {
		t.Fatal("poll without state: no error")
	}
	srv := fakeSignupServer(t, key, secret, 0)
	_ = os.MkdirAll(filepath.Join(dir, "agent-signup"), 0o700)
	state := `{"server":"` + srv.URL + `","signup_id":"s1","poll_secret":"` + secret + `","interval":5}`
	_ = os.WriteFile(filepath.Join(dir, "agent-signup", "s1.json"), []byte(state), 0o600)
	// someone else already collected the key: the second collect says delivered.
	_, _ = sandboxSignup(context.Background(), signupArgs{Poll: "s1"}, "", "", nil, noSleep, io.Discard, io.Discard)
	_ = os.WriteFile(filepath.Join(dir, "agent-signup", "s1.json"), []byte(state), 0o600)
	_ = os.Remove(filepath.Join(dir, "agent-signup", "ws9.key"))
	_, err := sandboxSignup(context.Background(), signupArgs{Poll: "s1"}, "", "", nil, noSleep, &out, &errb)
	if err == nil || !strings.Contains(err.Error(), "already delivered") {
		t.Fatalf("delivered: %v", err)
	}
}

func TestSandboxSignupNeedsServer(t *testing.T) {
	t.Setenv("RYSH_SANDBOX_DIR", t.TempDir())
	if _, err := sandboxSignup(context.Background(), signupArgs{Email: "a@example.com", AgentName: "bot"}, "", "", nil, noSleep, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "server") {
		t.Fatalf("no server: %v", err)
	}
}

// PD-CLI-LOGIN row 2: a product build's sign-up names its own login command
// and never the project file rysh.config.yaml.
func TestSandboxSignupNoServerSaysLogin(t *testing.T) {
	t.Setenv("RYSH_SANDBOX_DIR", t.TempDir())
	_, err := sandboxSignup(context.Background(), signupArgs{Email: "a@example.com", AgentName: "bot"}, "", filepath.Join(t.TempDir(), "aipod"), nil, noSleep, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "rysh login") || strings.Contains(err.Error(), "rysh.config.yaml") {
		t.Fatalf("no server: err = %v, want one naming rysh login and no config file", err)
	}
}

// With no sign-in saved yet, a finished sign-up becomes this computer's
// sign-in (owner-only, like rysh login), so rysh sandbox works at once; the
// output names no config file to edit.
func TestSandboxSignupSavesTheSignIn(t *testing.T) {
	const key, secret = "rysh_test_only_not_a_credential", "ps-test-only-not-a-credential"
	t.Setenv("RYSH_SANDBOX_DIR", t.TempDir())
	login := filepath.Join(t.TempDir(), "aipod")
	srv := fakeSignupServer(t, key, secret, 0)
	var out bytes.Buffer
	if code, err := sandboxSignup(context.Background(), signupArgs{Email: "a@example.com", AgentName: "bot", Server: srv.URL}, "", login, nil, noSleep, &out, io.Discard); err != nil || code != 0 {
		t.Fatalf("%d %v", code, err)
	}
	l, err := productlogin.Load(login)
	if err != nil || l.URL != srv.URL || l.WorkspaceID != "ws9" || l.APIKey != key {
		t.Fatalf("saved sign-in %+v, %v", l, err)
	}
	if s := out.String(); strings.Contains(s, "rysh.config.yaml") || strings.Contains(s, key) || !strings.Contains(s, login) {
		t.Fatalf("output names the config file, shows the key or does not name the sign-in dir:\n%s", s)
	}
}

// An existing sign-in is kept as it is; the output says where the new key is
// and names no config file to edit.
func TestSandboxSignupKeepsAnExistingSignIn(t *testing.T) {
	const key, secret = "rysh_test_only_not_a_credential", "ps-test-only-not-a-credential"
	dir := t.TempDir()
	t.Setenv("RYSH_SANDBOX_DIR", dir)
	login := filepath.Join(t.TempDir(), "aipod")
	old := productlogin.Login{URL: "https://aipod.run", WorkspaceID: "ws1", APIKey: "old-key"}
	if err := productlogin.Save(login, old); err != nil {
		t.Fatal(err)
	}
	srv := fakeSignupServer(t, key, secret, 0)
	var out bytes.Buffer
	if code, err := sandboxSignup(context.Background(), signupArgs{Email: "a@example.com", AgentName: "bot", Server: srv.URL}, "", login, nil, noSleep, &out, io.Discard); err != nil || code != 0 {
		t.Fatalf("%d %v", code, err)
	}
	if l, err := productlogin.Load(login); err != nil || l != old {
		t.Fatalf("sign-in changed to %+v, %v", l, err)
	}
	if s := out.String(); strings.Contains(s, "rysh.config.yaml") || !strings.Contains(s, filepath.Join(dir, "agent-signup", "ws9.key")) {
		t.Fatalf("output names the config file or not the new key file:\n%s", s)
	}
}
