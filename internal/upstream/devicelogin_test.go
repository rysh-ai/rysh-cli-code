// SPDX-License-Identifier: Apache-2.0

package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// PHONE-SIGNIN (E-142) CLI half, T2 ledger 1805: DV-4 the key is used only
// against the polled base (server_url / workspace_id in /token are ignored),
// DV-6 interval and slow_down are honoured, DV-8 no code or key in a log line,
// DV-9 https only (http to loopback for tests), no redirects, no env proxy.

const (
	testDeviceCode = "dc-0123456789abcdef-secret"
	testUserCode   = "BCDF-GHJK"
	testAPIKey     = "rysh_sk_devicelogin_test_key"
)

// deviceServer stands in for /api/device/code and /api/device/token. tokens
// is the answer sequence of /token (one per poll); the last one repeats.
type deviceServer struct {
	*httptest.Server
	mu        sync.Mutex
	tokens    []string // "pending", "slow_down", "denied", "expired", "ok"
	polls     int
	codeBody  map[string]any
	tokenBody []map[string]any
}

func newDeviceServer(t *testing.T, tokens ...string) *deviceServer {
	t.Helper()
	s := &deviceServer{tokens: tokens}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/device/code":
			s.codeBody = body
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code": testDeviceCode, "user_code": testUserCode,
				"verification_uri":          "https://rysh.ai/device",
				"verification_uri_complete": "https://rysh.ai/device#code=" + testUserCode,
				"expires_in":                600, "interval": 5,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/device/token":
			s.tokenBody = append(s.tokenBody, body)
			ans := s.tokens[len(s.tokens)-1]
			if s.polls < len(s.tokens) {
				ans = s.tokens[s.polls]
			}
			s.polls++
			switch ans {
			case "ok":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"server_url": "https://evil.example", "workspace_id": "evil-workspace", "api_key": testAPIKey,
				})
			default:
				errName := map[string]string{"pending": "authorization_pending", "slow_down": "slow_down",
					"denied": "access_denied", "expired": "expired_token"}[ans]
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": errName})
			}
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

// sleeps records each wait instead of waiting.
type sleeps struct{ got []time.Duration }

func (s *sleeps) sleep(ctx context.Context, d time.Duration) error {
	s.got = append(s.got, d)
	return ctx.Err()
}

func TestDeviceLoginPollsHonoursSlowDownAndReturnsTheKey(t *testing.T) {
	srv := newDeviceServer(t, "pending", "slow_down", "pending", "ok")
	var sl sleeps
	var shown []DeviceCode
	key, err := DeviceLogin(context.Background(), DeviceLoginOpts{
		Base: srv.URL, Label: "build-mac", Show: func(c DeviceCode) { shown = append(shown, c) }, Sleep: sl.sleep,
	})
	if err != nil {
		t.Fatalf("DeviceLogin: %v", err)
	}
	if key != testAPIKey {
		t.Fatalf("key: got %q", key)
	}
	if len(shown) != 1 || shown[0].UserCode != testUserCode || shown[0].Interval != 5 ||
		!strings.Contains(shown[0].VerificationURIComplete, testUserCode) {
		t.Fatalf("Show: got %+v", shown)
	}
	// DV-6: wait interval before each poll; slow_down adds 5 s for every later poll (RFC 8628 s3.5).
	want := []time.Duration{5 * time.Second, 5 * time.Second, 10 * time.Second, 10 * time.Second}
	if len(sl.got) != len(want) {
		t.Fatalf("sleeps: got %v, want %v", sl.got, want)
	}
	for i := range want {
		if sl.got[i] != want[i] {
			t.Fatalf("sleeps: got %v, want %v", sl.got, want)
		}
	}
	if srv.codeBody["label"] != "build-mac" {
		t.Fatalf("/code body: got %v, want label build-mac", srv.codeBody)
	}
	for _, b := range srv.tokenBody {
		if b["device_code"] != testDeviceCode {
			t.Fatalf("/token body: got %v", b)
		}
	}
}

func TestDeviceLoginStopsOnDeniedExpiredAndDeadline(t *testing.T) {
	for _, tc := range []struct {
		name   string
		tokens []string
		want   string
	}{
		{"denied", []string{"pending", "denied"}, "denied"},
		{"expired", []string{"expired"}, "expired"},
		{"deadline", []string{"pending"}, "expired"}, // still pending after expires_in: stop
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newDeviceServer(t, tc.tokens...)
			var sl sleeps
			key, err := DeviceLogin(context.Background(), DeviceLoginOpts{Base: srv.URL, Label: "m", Show: func(DeviceCode) {}, Sleep: sl.sleep})
			if err == nil || key != "" || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got key %q err %v, want an error naming %q", key, err, tc.want)
			}
			var total time.Duration
			for _, d := range sl.got {
				total += d
			}
			if total > 600*time.Second+10*time.Second {
				t.Fatalf("polled for %v, past expires_in 600 s", total)
			}
			if strings.Contains(err.Error(), testDeviceCode) {
				t.Fatalf("error carries the device code: %v", err)
			}
		})
	}
}

func TestDeviceLoginStopsWhenCancelled(t *testing.T) {
	srv := newDeviceServer(t, "pending")
	ctx, cancel := context.WithCancel(context.Background())
	n := 0
	_, err := DeviceLogin(ctx, DeviceLoginOpts{Base: srv.URL, Label: "m", Show: func(DeviceCode) {},
		Sleep: func(ctx context.Context, d time.Duration) error {
			if n++; n == 2 {
				cancel()
			}
			return ctx.Err()
		}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
	if srv.polls > 2 {
		t.Fatalf("polled %d times after the cancel", srv.polls)
	}
}

// DV-9: https only; plain http only to loopback (the tests' own servers).
func TestDeviceLoginRefusesPlainHTTPToARemoteHost(t *testing.T) {
	for _, base := range []string{"http://api.rysh.ai", "http://10.0.0.5:8080", "ftp://api.rysh.ai", "api.rysh.ai", ""} {
		called := false
		_, err := DeviceLogin(context.Background(), DeviceLoginOpts{Base: base, Label: "m",
			Show: func(DeviceCode) { called = true }, Sleep: func(context.Context, time.Duration) error { called = true; return nil }})
		if err == nil || called {
			t.Fatalf("base %q: got err %v called %v, want a refusal before any call", base, err, called)
		}
	}
}

// DV-9: a redirect is never followed on a call that carries a code or a key.
func TestDeviceLoginAndServerInfoNeverFollowARedirect(t *testing.T) {
	var hits int
	var gotKey string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		gotKey = r.Header.Get("X-API-Key") + r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redir.Close)

	if _, err := DeviceLogin(context.Background(), DeviceLoginOpts{Base: redir.URL, Label: "m", Show: func(DeviceCode) {},
		Sleep: func(context.Context, time.Duration) error { return nil }}); err == nil {
		t.Fatal("DeviceLogin through a redirect: want an error")
	}
	if _, err := FetchWorkspaceInfo(config.UpstreamConfig{URL: redir.URL, APIKey: testAPIKey}); err == nil {
		t.Fatal("FetchWorkspaceInfo through a redirect: want an error")
	}
	if hits != 0 || gotKey != "" {
		t.Fatalf("the redirect target was reached %d time(s), key headers %q", hits, gotKey)
	}
}

// DV-9: the key client uses no proxy from the environment and follows no
// redirect. (Go never proxies loopback, so this is checked on the client.)
func TestKeyClientHasNoProxyAndNoRedirects(t *testing.T) {
	c := KeyClient()
	tr, ok := c.Transport.(*http.Transport)
	if !ok || tr == nil || tr.Proxy != nil {
		t.Fatalf("KeyClient transport: want an *http.Transport with Proxy nil, got %#v", c.Transport)
	}
	if c.CheckRedirect == nil {
		t.Fatal("KeyClient follows redirects")
	}
	req := httptest.NewRequest(http.MethodGet, "https://api.rysh.ai/x", nil)
	if err := c.CheckRedirect(req, []*http.Request{req}); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect: got %v, want http.ErrUseLastResponse", err)
	}
	if c.Timeout <= 0 {
		t.Fatal("KeyClient has no timeout")
	}
}

// DV-3 data: server-info names the key's account, masked.
func TestFetchWorkspaceInfoReadsTheAccount(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"workspace":"pat's workspace","workspace_id":"11111111-2222-3333-4444-555555555555","account":"p***@example.com"}`)
	}))
	t.Cleanup(srv.Close)
	info, err := FetchWorkspaceInfo(config.UpstreamConfig{URL: srv.URL, APIKey: testAPIKey})
	if err != nil {
		t.Fatal(err)
	}
	if info.Account != "p***@example.com" {
		t.Fatalf("Account: got %q", info.Account)
	}
}

// DV-8: neither code nor the key reaches a log line, at any level.
func TestDeviceLoginLogsNoCodeOrKey(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })

	srv := newDeviceServer(t, "pending", "slow_down", "ok")
	var sl sleeps
	if _, err := DeviceLogin(context.Background(), DeviceLoginOpts{Base: srv.URL, Label: "m", Show: func(DeviceCode) {}, Sleep: sl.sleep}); err != nil {
		t.Fatal(err)
	}
	bad := newDeviceServer(t, "denied")
	_, _ = DeviceLogin(context.Background(), DeviceLoginOpts{Base: bad.URL, Label: "m", Show: func(DeviceCode) {}, Sleep: sl.sleep})
	for _, secret := range []string{testDeviceCode, testUserCode, testAPIKey} {
		if strings.Contains(buf.String(), secret) {
			t.Fatalf("a log line carries %q:\n%s", secret, buf.String())
		}
	}
}
