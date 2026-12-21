// SPDX-License-Identifier: Apache-2.0

package upstream

// ASSIST-WA F0 (security-lead-rysh-code row 16123): the channel credentials
// fetch carries the workspace key, so it goes over the key client like every
// other key call (KeyClient, T2 ledger 1805 DV-9):
//   K1 a redirect is not followed: the key is never replayed to the target;
//   K2 the key goes to https, or plain http only to this machine.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestFetchConnectionCredentialsFollowsNoRedirect(t *testing.T) {
	var followed atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/elsewhere", func(w http.ResponseWriter, r *http.Request) {
		followed.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"connection_id":"conn-x","workspace_id":"ws-1","secrets":{"access_token":"t"}}`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	creds, err := FetchConnectionCredentials(cfgFor(srv.URL), "whatsapp")
	if n := followed.Load(); n != 0 {
		t.Errorf("the redirect was followed %d time(s): the key was sent on to its target", n)
	}
	if err == nil {
		t.Errorf("a 302 answer gave credentials %+v, want an error", creds)
	}
}

func TestFetchConnectionCredentialsSendsTheKeyOnlyOverHTTPS(t *testing.T) {
	_, err := FetchConnectionCredentials(cfgFor("http://rysh.example.invalid"), "whatsapp")
	if err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("plain http to a remote host: err = %v, want a refusal naming https (nothing sent)", err)
	}
}
