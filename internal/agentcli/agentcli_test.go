// SPDX-License-Identifier: Apache-2.0

package agentcli

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

type fake struct {
	paths map[string]string
	out   map[string]string // "bin arg arg" -> output
	fail  map[string]bool
	env   map[string]string
	calls []string
}

func (f *fake) look(name string) (string, error) {
	if p, ok := f.paths[name]; ok {
		return p, nil
	}
	return "", errors.New("not found")
}

func (f *fake) run(_ context.Context, _, path string, args ...string) ([]byte, error) {
	key := strings.Join(append([]string{path}, args...), " ")
	f.calls = append(f.calls, key)
	if f.fail[key] {
		return []byte(f.out[key]), errors.New("exit 1")
	}
	return []byte(f.out[key]), nil
}

func (f *fake) getenv(k string) string { return f.env[k] }

func (f *fake) check(kind string) Result {
	return Check(context.Background(), kind, Deps{LookPath: f.look, Run: f.run, Getenv: f.getenv})
}

func TestAgentsStartWithTheFour(t *testing.T) {
	var kinds []string
	for _, a := range Agents() {
		kinds = append(kinds, a.Kind)
		if a.Proxy == "" {
			t.Errorf("%s has no proxy line", a.Kind)
		}
	}
	if !slices.Equal(kinds[:4], []string{"claude", "codex", "opencode", "cursor"}) {
		t.Fatalf("agents = %v", kinds)
	}
}

func TestCheckClaude(t *testing.T) {
	f := &fake{paths: map[string]string{"claude": "/b/claude"}, out: map[string]string{"/b/claude auth status": `{"loggedIn":true,"email":"secret@example.com"}`}}
	if r := f.check("claude"); r.Status != Ready || strings.Contains(r.Detail, "secret@") {
		t.Errorf("logged in: %+v", r)
	}
	f.out["/b/claude auth status"] = `{"loggedIn":false}`
	if r := f.check("claude"); r.Status != NotLoggedIn {
		t.Errorf("logged out: %+v", r)
	}
	f.out["/b/claude auth status"] = `garbage`
	if r := f.check("claude"); r.Status != Unknown {
		t.Errorf("unreadable: %+v", r)
	}
}

func TestCheckCodex(t *testing.T) {
	f := &fake{paths: map[string]string{"codex": "/b/codex"}, out: map[string]string{"/b/codex login status": "Logged in using ChatGPT"}}
	if r := f.check("codex"); r.Status != Ready {
		t.Errorf("logged in: %+v", r)
	}
	f.out["/b/codex login status"] = "Not logged in"
	f.fail = map[string]bool{"/b/codex login status": true}
	if r := f.check("codex"); r.Status != NotLoggedIn {
		t.Errorf("logged out: %+v", r)
	}
}

func TestCheckCursor(t *testing.T) {
	f := &fake{paths: map[string]string{"cursor-agent": "/b/cursor-agent", "agent": "/somewhere/else/agent"},
		out: map[string]string{"/b/cursor-agent status": "✓ Logged in as someone@example.com"}}
	r := f.check("cursor")
	if r.Status != Ready || r.Path != "/b/cursor-agent" || strings.Contains(r.Detail, "someone@") {
		t.Errorf("logged in: %+v", r)
	}
	f.out["/b/cursor-agent status"] = "Not logged in. Run agent login"
	if r := f.check("cursor"); r.Status != NotLoggedIn {
		t.Errorf("logged out: %+v", r)
	}
	f.out["/b/cursor-agent status"] = "something new"
	if r := f.check("cursor"); r.Status != Unknown {
		t.Errorf("unknown wording must not read as ready: %+v", r)
	}
	f.env = map[string]string{"CURSOR_API_KEY": "synthetic"}
	n := len(f.calls)
	if r := f.check("cursor"); r.Status != Ready || !strings.Contains(r.Detail, "CURSOR_API_KEY") || strings.Contains(r.Detail, "synthetic") {
		t.Errorf("key by name: %+v", r)
	}
	if len(f.calls) != n {
		t.Error("with CURSOR_API_KEY set the status command still ran")
	}
	// A generic "agent" on PATH is never taken for Cursor's.
	g := &fake{paths: map[string]string{"agent": "/usr/local/bin/agent"}}
	if r := g.check("cursor"); r.Status != NotInstalled {
		t.Errorf("generic agent: %+v", r)
	}
}

func TestCheckOpenCode(t *testing.T) {
	f := &fake{paths: map[string]string{"opencode": "/b/opencode"}}
	if r := f.check("opencode"); r.Status != Unknown || !strings.Contains(r.Detail, "/connect") {
		t.Errorf("no key: %+v", r)
	}
	f.env = map[string]string{"ANTHROPIC_API_KEY": "synthetic"}
	if r := f.check("opencode"); r.Status != Ready || !strings.Contains(r.Detail, "ANTHROPIC_API_KEY") || strings.Contains(r.Detail, "synthetic") {
		t.Errorf("key by name: %+v", r)
	}
	if len(f.calls) != 0 {
		t.Errorf("opencode check ran a command: %v", f.calls)
	}
}

func TestCheckNotInstalledAndUnknownKind(t *testing.T) {
	f := &fake{}
	for _, k := range []string{"claude", "codex", "opencode", "cursor"} {
		if r := f.check(k); r.Status != NotInstalled {
			t.Errorf("%s: %+v", k, r)
		}
	}
	if r := f.check("aider"); r.Status != Unknown || !strings.Contains(r.Detail, "unknown agent") {
		t.Errorf("unknown kind: %+v", r)
	}
}
