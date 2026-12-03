// SPDX-License-Identifier: Apache-2.0

package localonly_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/activation"
	"github.com/rysh-ai/rysh-cli-code/internal/company"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/familyclient"
	"github.com/rysh-ai/rysh-cli-code/internal/limits"
	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
	"github.com/rysh-ai/rysh-cli-code/internal/registry"
	"github.com/rysh-ai/rysh-cli-code/internal/upstream"
)

// TestLocalOnlySendsNothingToARyshServer drives each rysh-server client at a
// recording server with local-only on: every call fails, none arrives.
func TestLocalOnlySendsNothingToARyshServer(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	t.Setenv(localonly.EnvVar, "1")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	rep := &activation.Reporter{StatePath: filepath.Join(t.TempDir(), "activation.json"), HTTP: srv.Client()}
	if out, _ := rep.ReportAgentPane(ctx, activation.Conn{URL: srv.URL, Key: "synthetic-key"}); out != activation.OptedOut {
		t.Errorf("activation outcome = %v, want OptedOut", out)
	}
	up := config.UpstreamConfig{Enabled: true, URL: srv.URL, APIKey: "synthetic-key"}
	if _, err := upstream.FetchWorkspaceInfo(up); err == nil {
		t.Error("upstream FetchWorkspaceInfo succeeded")
	}
	if _, err := company.NewClient(srv.URL, "synthetic-key").Deadlines(ctx, "co-1"); err == nil {
		t.Error("company client succeeded")
	}
	if _, err := familyclient.New(srv.URL, familyclient.NewAuth("a", "r")).Families(ctx); err == nil {
		t.Error("family client succeeded")
	}
	if _, err := limits.NewChecker(srv.URL, "synthetic-key").ServerCheckCreate(limits.ResourceUsage{}); err == nil {
		t.Error("limits check succeeded")
	}
	if _, err := registry.FetchIndex(registry.DefaultIndexURL, time.Second); err == nil {
		t.Error("the packages.rysh.ai index was fetched")
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("%d request(s) reached the server with local-only on", n)
	}
}

// A local index stays usable: local-only blocks rysh's servers, not the disk
// or a registry on this machine.
func TestLocalOnlyKeepsALoopbackIndex(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"schema_version":1,"packages":{}}`))
	}))
	defer srv.Close()
	t.Setenv(localonly.EnvVar, "1")
	_, err := registry.FetchIndex(srv.URL+"/index.json", 5*time.Second)
	if err != nil && strings.Contains(err.Error(), "local-only") {
		t.Errorf("loopback index refused by local-only mode: %v", err)
	}
	if hits.Load() != 1 {
		t.Errorf("the loopback index was not fetched (%d requests)", hits.Load())
	}
}
