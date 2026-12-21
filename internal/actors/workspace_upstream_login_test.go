// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// PHONE-SIGNIN (E-142) CLI half, T2 ledger 1805: after the device flow mints a
// key, ##upstream login applies it like ##upstream connect (CC-1), against the
// base it polled only (DV-4: workspace from the key's own server-info), stores
// the key by privfile 0600 (DV-9), and names the workspace and the masked
// account before the restart line (DV-3, the reverse-flow check).

const loginTestKey = "rysh_sk_upstream_login_test_key"

func TestFinishUpstreamLoginUsesThePolledBaseAndPrintsTheAccount(t *testing.T) {
	srv := newWSInfoServer(t, http.StatusOK,
		`{"workspace":"pat-ws","workspace_id":"`+testWorkspaceUUID+`","account":"p***@example.com"}`)
	path := seedConfigFile(t)
	w := connectActor(path)
	var out strings.Builder
	w.finishUpstreamLogin(&out, srv.URL, loginTestKey)

	if srv.gotAPIKey != loginTestKey {
		t.Fatalf("the key was not probed against the polled base (got %q)", srv.gotAPIKey)
	}
	cfgText := readFile(t, path)
	if !strings.Contains(cfgText, srv.URL) || !strings.Contains(cfgText, testWorkspaceUUID) {
		t.Fatalf("config lacks the polled base or the key's workspace:\n%s", cfgText)
	}
	if strings.Contains(cfgText, loginTestKey) {
		t.Fatal("the key is in rysh.config.yaml")
	}
	if !strings.Contains(cfgText, "keep this comment") {
		t.Fatal("the user's config comment was lost")
	}

	// DV-9: the key sits in the secrets tier, mode 0600, and nowhere else in the rysh dir's config.
	var found []string
	_ = filepath.Walk(filepath.Join(config.RyshDirForConfigFile(path), "secrets"), func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.Mode().IsRegular() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), loginTestKey) {
				if fi.Mode().Perm() != 0o600 {
					t.Errorf("%s holds the key with mode %v, want 0600", p, fi.Mode().Perm())
				}
				found = append(found, p)
			}
		}
		return nil
	})
	if len(found) != 1 {
		t.Fatalf("the key is stored in %d secrets file(s), want 1: %v", len(found), found)
	}

	text := out.String()
	if strings.Contains(text, loginTestKey) {
		t.Fatal("the output prints the key")
	}
	acct := strings.Index(text, "p***@example.com")
	ws := strings.Index(text, "pat-ws")
	restart := strings.Index(text, "restart rysh")
	if acct < 0 || ws < 0 || restart < 0 || acct > restart || ws > restart {
		t.Fatalf("want the workspace and the masked account before the restart line:\n%s", text)
	}
	if !w.cfg.Upstream.Enabled || w.cfg.Upstream.URL != srv.URL || w.cfg.Upstream.Workspace != testWorkspaceUUID {
		t.Fatalf("running config not applied: %+v", w.cfg.Upstream)
	}
}

// DV-3: an account the server sends unmasked is masked before it is printed.
func TestFinishUpstreamLoginMasksAnUnmaskedAccount(t *testing.T) {
	srv := newWSInfoServer(t, http.StatusOK,
		`{"workspace":"pat-ws","workspace_id":"`+testWorkspaceUUID+`","account":"pat@example.com"}`)
	w := connectActor(seedConfigFile(t))
	var out strings.Builder
	w.finishUpstreamLogin(&out, srv.URL, loginTestKey)
	if !strings.Contains(out.String(), "p***@example.com") || strings.Contains(out.String(), "pat@example.com") {
		t.Fatalf("want the account masked as p***@example.com:\n%s", out.String())
	}
}

// DV-3: when the server names no account, the line still says so: the user is
// never left to assume the key is theirs.
func TestFinishUpstreamLoginSaysWhenTheAccountIsUnknown(t *testing.T) {
	srv := newWSInfoServer(t, http.StatusOK, `{"workspace":"pat-ws","workspace_id":"`+testWorkspaceUUID+`"}`)
	w := connectActor(seedConfigFile(t))
	var out strings.Builder
	w.finishUpstreamLogin(&out, srv.URL, loginTestKey)
	text := out.String()
	acct := strings.Index(text, "account")
	if acct < 0 || !strings.Contains(text[acct:], "unknown") || acct > strings.Index(text, "restart rysh") {
		t.Fatalf("want an account line saying unknown before the restart line:\n%s", text)
	}
}

func TestFinishUpstreamLoginRejectedKeyWritesNothing(t *testing.T) {
	srv := newWSInfoServer(t, http.StatusUnauthorized, `{"error":"invalid api key"}`)
	path := seedConfigFile(t)
	w := connectActor(path)
	var out strings.Builder
	w.finishUpstreamLogin(&out, srv.URL, loginTestKey)
	if readFile(t, path) != seedConfigYAML {
		t.Fatal("a rejected key changed the config")
	}
	if !strings.Contains(out.String(), "nothing was written") || strings.Contains(out.String(), loginTestKey) {
		t.Fatalf("want a failure that writes nothing and never prints the key:\n%s", out.String())
	}
	if w.cfg.Upstream.Enabled {
		t.Fatal("a rejected key enabled upstream")
	}
}

// DV-9: a plain-http remote server is refused at once, before any poll starts.
func TestUpstreamLoginRefusesPlainHTTPRemote(t *testing.T) {
	w := connectActor(seedConfigFile(t))
	var out strings.Builder
	w.handleUpstreamLogin(&out, "p1", []string{"http://api.rysh.ai"})
	if !strings.Contains(out.String(), "https") {
		t.Fatalf("want a refusal naming https:\n%s", out.String())
	}
	if w.upstreamLoginCancel != nil {
		t.Fatal("a refused login started a poll")
	}
}
