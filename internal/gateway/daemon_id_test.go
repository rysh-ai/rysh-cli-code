// SPDX-License-Identifier: Apache-2.0

package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
)

// TC (founder-tools, root out/founder-tools-tc-api.md): the daemon gets a
// server-minted id once per (workspace, session), keeps it in the rysh dir,
// and falls back to today's id when the server cannot give one.

const minted = "0123456789abcdef0123456789abcdef"

func daemonServer(t *testing.T, status int, body string, calls *atomic.Int32, auth *string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/api/workspaces/ws1/gateway/daemons" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		if auth != nil {
			*auth = r.Header.Get("Authorization")
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDaemonIDRegistersOnceAndPersists(t *testing.T) {
	var calls atomic.Int32
	var auth string
	srv := daemonServer(t, http.StatusCreated, `{"daemon_id":"`+minted+`"}`, &calls, &auth)
	cfg := config.UpstreamConfig{URL: srv.URL, Workspace: "ws1", APIKey: "k-test"}
	dir := t.TempDir()
	if got := DaemonIDFor(context.Background(), cfg, dir, "dev", "dev"); got != minted {
		t.Fatalf("got %q", got)
	}
	if auth != "Bearer k-test" {
		t.Fatalf("auth %q", auth)
	}
	if got := DaemonIDFor(context.Background(), cfg, dir, "dev", "dev"); got != minted || calls.Load() != 1 {
		t.Fatalf("second call: %q, server called %d times (want 1)", got, calls.Load())
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "gateway", "daemon-*.json"))
	if len(matches) != 1 {
		t.Fatalf("persisted files %v", matches)
	}
	if runtime.GOOS == "windows" {
		if err := privfile.Check(matches[0]); err != nil {
			t.Fatalf("daemon id file not owner-only: %v", err)
		}
	} else {
		if fi, err := os.Stat(matches[0]); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v %v", fi, err)
		}
	}
	// Another session in the same workspace gets its own registration.
	if got := DaemonIDFor(context.Background(), cfg, dir, "other", "other"); got != minted || calls.Load() != 2 {
		t.Fatalf("other session: %q calls %d", got, calls.Load())
	}
}

func TestDaemonIDFallsBack(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
	}{
		"too many":    {http.StatusConflict, `{"code":"too_many_daemons"}`},
		"forbidden":   {http.StatusForbidden, `{}`},
		"bad id":      {http.StatusCreated, `{"daemon_id":"not-hex; rm -rf"}`},
		"bad json":    {http.StatusCreated, `nope`},
		"server down": {http.StatusInternalServerError, `{}`},
	} {
		var calls atomic.Int32
		srv := daemonServer(t, c.status, c.body, &calls, nil)
		cfg := config.UpstreamConfig{URL: srv.URL, Workspace: "ws1", APIKey: "k"}
		dir := t.TempDir()
		if got := DaemonIDFor(context.Background(), cfg, dir, "dev", "dev"); got != "dev" {
			t.Errorf("%s: got %q, want the fallback", name, got)
		}
		if m, _ := filepath.Glob(filepath.Join(dir, "gateway", "daemon-*.json")); len(m) != 0 {
			t.Errorf("%s: a failed registration was persisted", name)
		}
	}
	// No upstream configured: no request at all.
	if got := DaemonIDFor(context.Background(), config.UpstreamConfig{}, t.TempDir(), "dev", "dev"); got != "dev" {
		t.Errorf("no upstream: %q", got)
	}
}

// A tampered stored id is not used; the daemon registers again.
func TestDaemonIDIgnoresABadStoredID(t *testing.T) {
	var calls atomic.Int32
	srv := daemonServer(t, http.StatusCreated, `{"daemon_id":"`+minted+`"}`, &calls, nil)
	cfg := config.UpstreamConfig{URL: srv.URL, Workspace: "ws1", APIKey: "k"}
	dir := t.TempDir()
	p := daemonIDPath(dir, "ws1", "dev")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"daemon_id":"zzz"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := DaemonIDFor(context.Background(), cfg, dir, "dev", "dev"); got != minted || calls.Load() != 1 {
		t.Fatalf("got %q calls %d", got, calls.Load())
	}
}
