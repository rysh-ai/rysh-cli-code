// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/limits"
)

// PANE-CAP 2 (rysh-tiers d5818622; 5c3a1839 3185 RC-C3): the subscription
// limit checker is built once, at workspace start, from the upstream config of
// that moment. ##upstream connect and ##upstream login (applyUpstreamKey)
// change the URL and key of the running session but kept the old checker, so a
// session went on refusing panes on the old key's plan (or, started without
// upstream, never checked at all) until a restart.

// limitsUpstream stands in for both server routes a connect touches: the
// /api/server-info lookup and /api/resource/limits. It records the key each
// limits request carried.
type limitsUpstream struct {
	*httptest.Server
	mu       sync.Mutex
	limitKey []string
}

func newLimitsUpstream(t *testing.T, maxPanes int) *limitsUpstream {
	t.Helper()
	s := &limitsUpstream{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/server-info":
			_, _ = w.Write([]byte(`{"workspace":"acme","workspace_id":"` + testWorkspaceUUID + `"}`))
		case "/api/resource/limits":
			s.mu.Lock()
			s.limitKey = append(s.limitKey, r.Header.Get("X-API-Key"))
			s.mu.Unlock()
			_ = json.NewEncoder(w).Encode(limits.ResourceLimits{PlanID: "team", PlanName: "Team", MaxPanes: maxPanes})
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *limitsUpstream) keys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.limitKey...)
}

// A session holding the old key's 30-pane plan connects with a key whose plan
// allows 200: the 31st pane is no longer refused on the old plan, and the
// checker now asks the new server with the new key.
func TestUpstreamConnectRebuildsTheLimitChecker(t *testing.T) {
	srv := newLimitsUpstream(t, 200)
	w := connectActor(seedConfigFile(t))
	oldSrv := newLimitsUpstream(t, 30)
	old := limits.NewChecker(oldSrv.URL, "rysh_sk_old_key")
	if err := old.FetchLimits(); err != nil {
		t.Fatal(err)
	}
	w.limitChecker = old
	w.resCounts.panes = 30
	if w.checkLimits(1) == nil {
		t.Fatal("setup: the old checker should refuse pane 31 on the 30-pane plan")
	}

	upstreamCmd(t, w, "connect", srv.URL, "rysh_sk_new_key")
	if err := w.takeRyshFailure(); err != nil {
		t.Fatalf("connect failed: %v", err)
	}

	if w.limitChecker == nil || w.limitChecker == old {
		t.Fatal("connect kept the limit checker built at start for the old key")
	}
	if err := w.limitChecker.FetchLimits(); err != nil {
		t.Fatalf("FetchLimits on the new checker: %v", err)
	}
	for _, k := range srv.keys() {
		if k != "rysh_sk_new_key" {
			t.Errorf("limits fetched with key %q, want the connected key", k)
		}
	}
	if len(srv.keys()) == 0 {
		t.Error("the new checker never asked the connected server for limits")
	}
	if err := w.checkLimits(1); err != nil {
		t.Errorf("pane 31 refused after connecting to a 200-pane plan: %v", err)
	}
}

// A session started without upstream has no checker at all; connecting gives
// it one for the connected key.
func TestUpstreamConnectBuildsAMissingLimitChecker(t *testing.T) {
	srv := newLimitsUpstream(t, 5)
	w := connectActor(seedConfigFile(t))

	upstreamCmd(t, w, "connect", srv.URL, "rysh_sk_new_key")
	if err := w.takeRyshFailure(); err != nil {
		t.Fatalf("connect failed: %v", err)
	}

	if w.limitChecker == nil {
		t.Fatal("connect left the session without a limit checker")
	}
	if err := w.limitChecker.FetchLimits(); err != nil {
		t.Fatalf("FetchLimits: %v", err)
	}
	w.resCounts.panes = 5
	if w.checkLimits(1) == nil {
		t.Error("pane 6 allowed on the connected 5-pane plan")
	}
}
