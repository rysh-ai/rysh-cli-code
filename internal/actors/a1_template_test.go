// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
)

// ONBOARD-2 C3 (sprint 0.2.30 row E, a1-cli-contract amendment 2026-12-05): a
// template's word goes only when the agent in the pane that template opened
// really starts, through the same A1 path (trust, one key pair, marker, once
// per server and word per process), never from the onboard command itself.
func TestA1TemplateWordGoesWhenItsPaneStarts(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
		rw.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	got := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(bodies)
	}

	w := a1Workspace(t, srv.URL, nil, nil)
	if err := w.markTemplatePane("p1", "fix-a-bug"); err != nil {
		t.Fatalf("markTemplatePane: %v", err)
	}
	if err := w.markTemplatePane("p2", "rm -rf"); err == nil {
		t.Fatal("an unknown template name was taken")
	}
	w.noteAgentStarted("p0") // another pane: agent_pane only
	w.activationWG.Wait()
	if b := got(); !slices.Equal(b, []string{`{"event":"agent_pane"}`}) {
		t.Fatalf("after p0: %q", b)
	}
	w.noteAgentStarted("p1") // the template's pane: its word, once
	w.activationWG.Wait()
	if b := got(); !slices.Equal(b, []string{`{"event":"agent_pane"}`, `{"event":"template:fix-a-bug"}`}) {
		t.Fatalf("after p1: %q", b)
	}
	w.noteAgentStarted("p1") // a restart of the same agent sends nothing more
	w.activationWG.Wait()
	if n := len(got()); n != 2 {
		t.Fatalf("%d requests after a second start in p1, want 2", n)
	}

	// Untrusted: the pane is marked, nothing is sent.
	u := a1Workspace(t, srv.URL, nil, nil)
	u.cfg.WorkspaceUntrusted = true
	_ = u.markTemplatePane("p1", "fix-a-bug")
	u.noteAgentStarted("p1")
	u.activationWG.Wait()
	if n := len(got()); n != 2 {
		t.Fatalf("an untrusted workspace sent: %d requests", n)
	}
}
