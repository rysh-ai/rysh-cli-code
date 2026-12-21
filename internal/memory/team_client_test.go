// SPDX-License-Identifier: Apache-2.0

package memory

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// security-lead-rysh-code 15842 TM-1: secureBase checks only the first URL,
// so the key client must never follow a redirect and never use an
// environment proxy; and team memory is a rysh-server call, so local-only
// mode sends nothing.

func TestTeamKeyClientFollowsNoRedirect(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization")+r.Header.Get("X-API-Key"))
		mu.Unlock()
		_, _ = w.Write([]byte(`{"entries":[],"members":[]}`))
	}))
	t.Cleanup(other.Close)
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(first.Close)

	tm := &Team{RyshDir: t.TempDir(), Base: first.URL, Workspace: teamWS, APIKey: "team-test-key", Client: NewTeamClient()}
	if err := tm.Pull(); err == nil {
		t.Error("a redirected pull succeeded")
	}
	if _, err := tm.Add(KindNote, "use tabs"); err == nil {
		t.Error("a redirected add succeeded")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 0 {
		t.Fatalf("the redirect target got %d request(s); the key client followed a redirect", len(seen))
	}
}

func TestTeamKeyClientUsesNoEnvironmentProxy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9")
	c := NewTeamClient()
	tr, ok := c.Transport.(*http.Transport)
	if !ok || tr == nil {
		t.Fatalf("key client transport %T, want its own *http.Transport (the default one reads proxy env)", c.Transport)
	}
	if tr.Proxy != nil {
		req, _ := http.NewRequest(http.MethodGet, "https://rysh.example.com/api", nil)
		if u, err := tr.Proxy(req); err != nil || u != nil {
			t.Fatalf("key client would send through proxy %v (err %v)", u, err)
		}
	}
	if c.CheckRedirect == nil {
		t.Fatal("key client has no redirect refusal")
	}
	if c.Timeout <= 0 {
		t.Fatal("key client has no timeout")
	}
}

func TestTeamSendsNothingInLocalOnlyMode(t *testing.T) {
	f := newFakeTeamServer(t)
	t.Setenv(localonly.EnvVar, "1")
	tm := f.team(t)
	_, addErr := tm.Add(KindNote, "use tabs")
	pullErr := tm.Pull()
	forgetErr := tm.Forget("t1")
	if p, g := f.counts(); p != 0 || g != 0 || len(f.keys) != 0 {
		t.Fatalf("local-only mode sent %d post(s), %d get(s)", p, g)
	}
	for name, err := range map[string]error{"add": addErr, "pull": pullErr, "forget": forgetErr} {
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "local-only") {
			t.Errorf("%s in local-only mode: %v, want a refusal naming local-only", name, err)
		}
	}
}
