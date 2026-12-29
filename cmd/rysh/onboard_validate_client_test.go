// SPDX-License-Identifier: Apache-2.0

package main

// The provider check sends the API key (security-lead row 16099): it goes to
// the base host only, never along a redirect, never through a proxy named in
// the environment, and never in plain http to another computer.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestValidateProviderDoesNotFollowRedirect: a base that answers with a
// redirect gets the key; the redirect target gets nothing, and the check fails.
func TestValidateProviderDoesNotFollowRedirect(t *testing.T) {
	var target atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target.Add(1)
		w.Write([]byte(`{"data":[{"id":"m"}]}`))
	}))
	defer other.Close()
	base := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.RequestURI(), http.StatusFound)
	}))
	defer base.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := validateProvider(ctx, "anthropic", "", "k-test", base.URL)
	if n := target.Load(); n != 0 {
		t.Fatalf("redirect target got %d request(s); the key must stay with the base host", n)
	}
	if err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("err = %v, want a redirect error", err)
	}
}

// TestValidateProviderIgnoresProxyEnv: HTTPS_PROXY in the environment is not
// used for the key. The check runs in a child process, so the proxy variables
// are there from its start (net/http reads them once per process).
func TestValidateProviderIgnoresProxyEnv(t *testing.T) {
	if os.Getenv("RYSH_TEST_PROVIDER_PROXY_CHILD") == "1" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		validateProvider(ctx, "anthropic", "", "k-test", "https://provider.invalid")
		return
	}
	var hits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer proxy.Close()

	cmd := exec.Command(os.Args[0], "-test.run=^TestValidateProviderIgnoresProxyEnv$")
	cmd.Env = append(os.Environ(), "RYSH_TEST_PROVIDER_PROXY_CHILD=1",
		"HTTPS_PROXY="+proxy.URL, "https_proxy="+proxy.URL, "NO_PROXY=", "no_proxy=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("the proxy from the environment got %d request(s)", n)
	}
}

// TestValidateProviderRefusesPlainHTTPToAnotherHost: a key goes over https,
// or over plain http only to this computer.
func TestValidateProviderRefusesPlainHTTPToAnotherHost(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := validateProvider(ctx, "openai", "", "k-test", "http://provider.invalid/v1")
	if err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("err = %v, want a refusal naming https", err)
	}
}

// TestValidateProviderLoopbackHTTPAllowed: a local model server (ollama's
// default base is http://127.0.0.1) is still checked over plain http.
func TestValidateProviderLoopbackHTTPAllowed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":[{"id":"llama-test"}]}`))
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	detail, err := validateProvider(ctx, "ollama", "", "k-test", srv.URL+"/v1")
	if err != nil || !strings.Contains(detail, "llama-test") {
		t.Fatalf("detail %q err %v", detail, err)
	}
}
