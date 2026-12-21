// SPDX-License-Identifier: Apache-2.0

package memory

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// TEAM-MEM cli commands (server 2fd0492c): DELETE /memory/:id for the author
// or an admin; POST with a non-member key is 403 member_key_required.

type forgetServer struct {
	*httptest.Server
	mu      sync.Mutex
	entries []TeamEntry
	deletes []string
	status  int // DELETE answer (0 = 204)
}

func newForgetServer(t *testing.T) *forgetServer {
	t.Helper()
	f := &forgetServer{entries: []TeamEntry{
		{ID: "t1", Kind: KindNote, Text: "use tabs", Author: "p***@example.com", AuthorID: "u1"},
		{ID: "t2", Kind: KindFact, Text: "ci on mac", Author: "q***@example.com", AuthorID: "u2"},
	}}
	base := "/api/workspaces/" + teamWS + "/memory"
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == base:
			_ = json.NewEncoder(w).Encode(map[string]any{"entries": f.entries, "members": []string{"u1", "u2"}})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, base+"/"):
			id := strings.TrimPrefix(r.URL.Path, base+"/")
			f.deletes = append(f.deletes, id)
			if f.status != 0 {
				w.WriteHeader(f.status)
				return
			}
			keep := f.entries[:0]
			for _, e := range f.entries {
				if e.ID != id {
					keep = append(keep, e)
				}
			}
			f.entries = keep
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func TestTeamForgetDeletesOnTheServerAndTheCache(t *testing.T) {
	f := newForgetServer(t)
	tm := &Team{RyshDir: t.TempDir(), Base: f.URL, Workspace: teamWS, APIKey: "team-test-key", Client: f.Client()}
	if err := tm.Pull(); err != nil {
		t.Fatal(err)
	}
	if err := tm.Forget("t1"); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	if len(f.deletes) != 1 || f.deletes[0] != "t1" {
		t.Fatalf("server saw deletes %v, want [t1]", f.deletes)
	}
	list, err := tm.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != "t2" {
		t.Fatalf("cache after forget: %+v, want only t2", list)
	}
}

func TestTeamForgetRefusesAnIDThatIsNotAnID(t *testing.T) {
	f := newForgetServer(t)
	tm := &Team{RyshDir: t.TempDir(), Base: f.URL, Workspace: teamWS, APIKey: "team-test-key", Client: f.Client()}
	for _, id := range []string{"", "../settings", "a/b", "t1?x=1", "%2e%2e", "t1#x", strings.Repeat("a", 65)} {
		if err := tm.Forget(id); err == nil {
			t.Errorf("Forget(%q) accepted", id)
		}
	}
	if len(f.deletes) != 0 {
		t.Fatalf("a refused id reached the server: %v", f.deletes)
	}
}

func TestTeamForgetNotMineExplained(t *testing.T) {
	f := newForgetServer(t)
	f.status = http.StatusForbidden
	tm := &Team{RyshDir: t.TempDir(), Base: f.URL, Workspace: teamWS, APIKey: "team-test-key", Client: f.Client()}
	err := tm.Forget("t2")
	if err == nil || !strings.Contains(err.Error(), "author or a workspace admin") {
		t.Fatalf("Forget of another's entry: %v", err)
	}
}

func TestTeamAddMemberKeyRequiredExplained(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "member_key_required", "message": "server text"})
	}))
	t.Cleanup(srv.Close)
	tm := &Team{RyshDir: t.TempDir(), Base: srv.URL, Workspace: teamWS, APIKey: "team-test-key", Client: srv.Client()}
	_, err := tm.Add(KindNote, "use tabs")
	if err == nil || !strings.Contains(err.Error(), "your own member key") || strings.Contains(err.Error(), "remove") {
		t.Fatalf("Add with a machine key: %v", err)
	}
}

// countingRT records every request and sends none.
type countingRT struct {
	mu sync.Mutex
	n  int
}

func (c *countingRT) RoundTrip(*http.Request) (*http.Response, error) {
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
	return nil, errors.New("no network in this test")
}

// The key goes over https, or plain http only to a loopback host.
func TestTeamRefusesPlainHTTPToARemoteHost(t *testing.T) {
	rt := &countingRT{}
	tm := &Team{RyshDir: t.TempDir(), Base: "http://rysh.example.com", Workspace: teamWS, APIKey: "team-test-key", Client: &http.Client{Transport: rt}}
	_, addErr := tm.Add(KindNote, "use tabs")
	pullErr := tm.Pull()
	forgetErr := tm.Forget("t1")
	if rt.n != 0 {
		t.Fatalf("%d request(s) went to a plain-http remote host", rt.n)
	}
	for name, err := range map[string]error{"add": addErr, "pull": pullErr, "forget": forgetErr} {
		if err == nil || !strings.Contains(err.Error(), "https") {
			t.Errorf("%s: %v, want a refusal naming https", name, err)
		}
	}
}
