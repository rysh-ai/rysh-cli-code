// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	sharedtools "github.com/rysh-ai/rysh-cli-shared/tools"
)

// memTokenStore is a TokenStore in memory (tests only).
type memTokenStore struct {
	mu sync.Mutex
	m  map[string]Token
}

func newMemTokenStore() *memTokenStore { return &memTokenStore{m: map[string]Token{}} }

func (s *memTokenStore) Load(key string) (Token, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.m[key]
	return t, ok, nil
}

func (s *memTokenStore) Save(key string, t Token) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[key] = t
	return nil
}

func (s *memTokenStore) Delete(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, key)
	return nil
}

// fakeOAuthServer is one TLS server that is both the MCP server (/mcp, which
// wants a bearer) and its authorization server.
type fakeOAuthServer struct {
	srv *httptest.Server

	mu          sync.Mutex
	access      string // the bearer /mcp takes
	refresh     string // the refresh token /token takes
	challenge   string
	authState   string
	authRedir   string
	authRes     string
	regRedirs   []string
	tokenCalls  int
	badRefresh  bool   // /token answers invalid_grant to a refresh
	issuer      string // "" = the server's own URL
	resource    string // "" = <base>/mcp
	noS256      bool
	tokenEP     string // "" = <base>/token
	bearersSeen []string
}

func newFakeOAuthServer(t *testing.T) *fakeOAuthServer {
	t.Helper()
	f := &fakeOAuthServer{access: "at-1", refresh: "rt-1"}
	mux := http.NewServeMux()
	f.srv = httptest.NewTLSServer(mux)
	t.Cleanup(f.srv.Close)
	base := f.srv.URL

	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.bearersSeen = append(f.bearersSeen, r.Header.Get("Authorization"))
		ok := r.Header.Get("Authorization") == "Bearer "+f.access
		f.mu.Unlock()
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token", resource_metadata="`+base+`/.well-known/oauth-protected-resource/mcp", scope="mcp.read"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var result any = map[string]any{}
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-06-18", "serverInfo": map[string]any{"name": "fake"}, "capabilities": map[string]any{}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "echo", "description": "echo", "inputSchema": map[string]any{"type": "object"}}}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	})
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		res := f.resource
		f.mu.Unlock()
		if res == "" {
			res = base + "/mcp"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"resource": res, "authorization_servers": []string{base}})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		iss, tep, noS := f.issuer, f.tokenEP, f.noS256
		f.mu.Unlock()
		if iss == "" {
			iss = base
		}
		if tep == "" {
			tep = base + "/token"
		}
		m := map[string]any{
			"issuer": iss, "authorization_endpoint": base + "/authorize", "token_endpoint": tep,
			"registration_endpoint": base + "/register", "response_types_supported": []string{"code"},
		}
		if !noS {
			m["code_challenge_methods_supported"] = []string{"S256"}
		}
		_ = json.NewEncoder(w).Encode(m)
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			RedirectURIs []string `json:"redirect_uris"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		f.regRedirs = req.RedirectURIs
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"client_id": "cid-1", "redirect_uris": req.RedirectURIs})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		f.mu.Lock()
		f.challenge, f.authState, f.authRedir, f.authRes = q.Get("code_challenge"), q.Get("state"), q.Get("redirect_uri"), q.Get("resource")
		f.mu.Unlock()
		if q.Get("code_challenge_method") != "S256" || q.Get("response_type") != "code" || q.Get("client_id") != "cid-1" {
			http.Error(w, "bad authorize request", http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, q.Get("redirect_uri")+"?code=code-1&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		defer f.mu.Unlock()
		f.tokenCalls++
		w.Header().Set("Content-Type", "application/json")
		fail := func(code string) {
			w.WriteHeader(http.StatusBadRequest)
			// A description that echoes the grant: it must never reach an error.
			_ = json.NewEncoder(w).Encode(map[string]any{"error": code, "error_description": "grant " + r.Form.Get("refresh_token") + r.Form.Get("code") + " refused"})
		}
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if r.Form.Get("code") != "code-1" || base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge ||
				r.Form.Get("redirect_uri") != f.authRedir || r.Form.Get("client_id") != "cid-1" || r.Form.Get("resource") != base+"/mcp" {
				fail("invalid_grant")
				return
			}
			f.access, f.refresh = "at-1", "rt-1"
		case "refresh_token":
			if f.badRefresh || r.Form.Get("refresh_token") != f.refresh || r.Form.Get("client_id") != "cid-1" || r.Form.Get("resource") != base+"/mcp" {
				fail("invalid_grant")
				return
			}
			f.access, f.refresh = "at-2", "rt-2"
		default:
			fail("unsupported_grant_type")
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": f.access, "refresh_token": f.refresh, "token_type": "Bearer", "expires_in": 3600})
	})
	return f
}

// client is the production OAuth client, trusting only the fake's TLS cert.
func (f *fakeOAuthServer) client(t *testing.T) *http.Client {
	t.Helper()
	c := newOAuthHTTPClient()
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("oauth client transport is %T, want *http.Transport", c.Transport)
	}
	tr.TLSClientConfig = f.srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	return c
}

// browser plays the user's browser: it opens the sign-in page and follows the
// one redirect to rysh's loopback page.
func (f *fakeOAuthServer) browser(t *testing.T) func(string) error {
	return func(authURL string) error {
		c := f.srv.Client()
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := c.Get(authURL)
		if err != nil {
			return err
		}
		resp.Body.Close()
		loc := resp.Header.Get("Location")
		if loc == "" {
			return fmt.Errorf("authorize answered %d with no redirect", resp.StatusCode)
		}
		go func() {
			if r, err := http.Get(loc); err == nil {
				r.Body.Close()
			}
		}()
		return nil
	}
}

func TestOAuthWWWAuthenticateParse(t *testing.T) {
	rm, scope := parseWWWAuthenticate(`Bearer error="invalid_token", resource_metadata="https://a.example/.well-known/oauth-protected-resource/mcp", scope="files:read files:write"`)
	if rm != "https://a.example/.well-known/oauth-protected-resource/mcp" || scope != "files:read files:write" {
		t.Fatalf("got %q %q", rm, scope)
	}
	if rm, scope := parseWWWAuthenticate(`Basic realm="x"`); rm != "" || scope != "" {
		t.Fatalf("non-Bearer challenge read as %q %q", rm, scope)
	}
}

// The credential client follows no redirect and takes no proxy from the
// environment (a redirect or a proxy could carry a code or a token away).
func TestOAuthClientNoRedirectNoEnvProxy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	c := newOAuthHTTPClient()
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport is %T, want *http.Transport", c.Transport)
	}
	if tr.Proxy != nil {
		t.Fatal("oauth client takes a proxy")
	}
	if c.CheckRedirect == nil || c.CheckRedirect(&http.Request{}, nil) == nil {
		t.Fatal("oauth client follows redirects")
	}
	srv := httptest.NewServer(http.RedirectHandler("http://127.0.0.1:1/elsewhere", http.StatusFound))
	defer srv.Close()
	if resp, err := c.Get(srv.URL); err == nil {
		resp.Body.Close()
		t.Fatal("redirect followed without an error")
	}
}

func TestOAuthCheckEndpoint(t *testing.T) {
	for _, tc := range []struct {
		url string
		ok  bool
	}{
		{"https://auth.example/token", true},
		{"http://auth.example/token", false},
		{"http://127.0.0.1:9000/token", true},
		{"http://localhost:9000/token", true},
		{"http://[::1]:9000/token", true},
		{"ftp://auth.example/token", false},
		{"https:///token", false},
		{"", false},
	} {
		if err := checkEndpoint(tc.url); (err == nil) != tc.ok {
			t.Errorf("checkEndpoint(%q) = %v, want ok=%v", tc.url, err, tc.ok)
		}
	}
}

func TestOAuthCanonicalResource(t *testing.T) {
	got, err := canonicalResource("HTTPS://MCP.Example.COM/mcp?x=1#frag")
	if err != nil || got != "https://mcp.example.com/mcp?x=1" {
		t.Fatalf("got %q %v", got, err)
	}
	if _, err := canonicalResource("not a url"); err == nil {
		t.Fatal("no error for a non-URL")
	}
}

func TestOAuthDiscover(t *testing.T) {
	f := newFakeOAuthServer(t)
	base := f.srv.URL
	wa := `Bearer resource_metadata="` + base + `/.well-known/oauth-protected-resource/mcp", scope="mcp.read"`
	m, err := discoverAuth(context.Background(), f.client(t), base+"/mcp", wa)
	if err != nil {
		t.Fatal(err)
	}
	if m.Resource != base+"/mcp" || m.Issuer != base || m.AuthorizationEndpoint != base+"/authorize" ||
		m.TokenEndpoint != base+"/token" || m.RegistrationEndpoint != base+"/register" || m.Scope != "mcp.read" {
		t.Fatalf("meta = %+v", m)
	}
	// No resource_metadata in the challenge: the well-known path under the server URL.
	if m, err := discoverAuth(context.Background(), f.client(t), base+"/mcp", ""); err != nil || m.TokenEndpoint != base+"/token" {
		t.Fatalf("well-known fallback: %+v %v", m, err)
	}

	for name, set := range map[string]func(){
		"resource for another server": func() { f.resource = "https://other.example/mcp" },
		"issuer not the server asked": func() { f.issuer = "https://evil.example" },
		"no S256":                     func() { f.noS256 = true },
		"plain-http token endpoint":   func() { f.tokenEP = "http://auth.example/token" },
	} {
		f.mu.Lock()
		f.resource, f.issuer, f.noS256, f.tokenEP = "", "", false, ""
		set()
		f.mu.Unlock()
		if _, err := discoverAuth(context.Background(), f.client(t), base+"/mcp", wa); err == nil {
			t.Errorf("%s: discovery accepted it", name)
		}
	}
}

func TestOAuthSignInFlow(t *testing.T) {
	f := newFakeOAuthServer(t)
	base := f.srv.URL
	store := newMemTokenStore()
	tok, err := SignIn{Client: f.client(t), Store: store, Open: f.browser(t), Timeout: 10 * time.Second}.Run(context.Background(), base+"/mcp", "")
	if err != nil {
		t.Fatal(err)
	}
	if tok.Access != "at-1" || tok.Refresh != "rt-1" || tok.ClientID != "cid-1" || tok.TokenEndpoint != base+"/token" || tok.Resource != base+"/mcp" {
		t.Fatalf("token = %+v", tok)
	}
	if tok.Expiry.Before(time.Now().Add(50 * time.Minute)) {
		t.Fatalf("expiry %v, want about an hour", tok.Expiry)
	}
	if saved, ok, _ := store.Load(base + "/mcp"); !ok || saved.Access != "at-1" {
		t.Fatalf("not saved: %+v %v", saved, ok)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.authRes != base+"/mcp" {
		t.Fatalf("authorize resource = %q", f.authRes)
	}
	u, err := url.Parse(f.authRedir)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" {
		t.Fatalf("redirect %q is not a loopback page", f.authRedir)
	}
	if len(f.regRedirs) != 1 || f.regRedirs[0] != f.authRedir {
		t.Fatalf("registered %v, authorized with %q", f.regRedirs, f.authRedir)
	}
	if len(f.authState) < 16 || len(f.challenge) < 43 {
		t.Fatalf("state %q / challenge %q too short", f.authState, f.challenge)
	}
}

// A callback with another state is refused: no token request is made.
func TestOAuthSignInStateMismatch(t *testing.T) {
	f := newFakeOAuthServer(t)
	store := newMemTokenStore()
	open := func(authURL string) error {
		u, _ := url.Parse(authURL)
		redir := u.Query().Get("redirect_uri")
		go func() {
			if r, err := http.Get(redir + "?code=code-1&state=forged"); err == nil {
				r.Body.Close()
			}
		}()
		return nil
	}
	_, err := SignIn{Client: f.client(t), Store: store, Open: open, Timeout: 5 * time.Second}.Run(context.Background(), f.srv.URL+"/mcp", "")
	if err == nil {
		t.Fatal("forged state accepted")
	}
	f.mu.Lock()
	calls := f.tokenCalls
	f.mu.Unlock()
	if calls != 0 {
		t.Fatalf("%d token request(s) after a forged state", calls)
	}
	if _, ok, _ := store.Load(f.srv.URL + "/mcp"); ok {
		t.Fatal("a token was saved")
	}
}

// A token endpoint's error text is not echoed: it may repeat the grant.
func TestOAuthErrorsCarryNoGrant(t *testing.T) {
	f := newFakeOAuthServer(t)
	f.badRefresh = true
	_, err := refreshGrant(context.Background(), f.client(t), Token{Refresh: "rt-secret-1", ClientID: "cid-1", TokenEndpoint: f.srv.URL + "/token", Resource: f.srv.URL + "/mcp"})
	if err == nil {
		t.Fatal("refresh refused but no error")
	}
	if strings.Contains(err.Error(), "rt-secret-1") {
		t.Fatalf("error carries the refresh token: %v", err)
	}
	if !strings.Contains(err.Error(), "invalid_grant") {
		t.Fatalf("error %q does not name the OAuth error", err)
	}
}

func oauthTransport(t *testing.T, f *fakeOAuthServer, store TokenStore) *httpTransport {
	t.Helper()
	c := f.client(t)
	return newHTTPTransport("fake", f.srv.URL+"/mcp", nil, c).withAuth(newOAuthAuth(store, f.srv.URL+"/mcp", c))
}

// A stored token the server no longer takes is refreshed once and the call
// sent again; the new grant is kept.
func TestOAuthTransportRefreshesOn401(t *testing.T) {
	f := newFakeOAuthServer(t)
	f.access = "at-live"
	base := f.srv.URL
	store := newMemTokenStore()
	_ = store.Save(base+"/mcp", Token{Access: "at-old", Refresh: "rt-1", ClientID: "cid-1", TokenEndpoint: base + "/token", Resource: base + "/mcp"})
	tr := oauthTransport(t, f, store)
	if _, err := tr.roundTrip(context.Background(), jsonrpcRequest{ID: json.RawMessage(`1`), Method: "initialize"}); err != nil {
		t.Fatal(err)
	}
	got, _, _ := store.Load(base + "/mcp")
	if got.Access != "at-2" || got.Refresh != "rt-2" {
		t.Fatalf("store = %+v, want the refreshed grant", got)
	}
	f.mu.Lock()
	last := f.bearersSeen[len(f.bearersSeen)-1]
	f.mu.Unlock()
	if last != "Bearer at-2" {
		t.Fatalf("last bearer %q", last)
	}
}

func TestOAuthTransportSignInNeeded(t *testing.T) {
	f := newFakeOAuthServer(t)
	base := f.srv.URL
	// No token at all.
	_, err := oauthTransport(t, f, newMemTokenStore()).roundTrip(context.Background(), jsonrpcRequest{ID: json.RawMessage(`1`), Method: "initialize"})
	if !errors.Is(err, ErrSignInNeeded) {
		t.Fatalf("no token: err = %v, want ErrSignInNeeded", err)
	}
	// A token whose refresh is refused.
	f.access, f.badRefresh = "at-live", true
	store := newMemTokenStore()
	_ = store.Save(base+"/mcp", Token{Access: "at-old", Refresh: "rt-1", ClientID: "cid-1", TokenEndpoint: base + "/token", Resource: base + "/mcp"})
	_, err = oauthTransport(t, f, store).roundTrip(context.Background(), jsonrpcRequest{ID: json.RawMessage(`1`), Method: "initialize"})
	if !errors.Is(err, ErrSignInNeeded) {
		t.Fatalf("refresh refused: err = %v, want ErrSignInNeeded", err)
	}
}

// A server that takes no bearer never touches the token store.
func TestOAuthTransportNoAuthServerSkipsStore(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	defer srv.Close()
	store := &countingStore{memTokenStore: newMemTokenStore()}
	tr := newHTTPTransport("open", srv.URL, nil, srv.Client()).withAuth(newOAuthAuth(store, srv.URL, srv.Client()))
	if _, err := tr.roundTrip(context.Background(), jsonrpcRequest{ID: json.RawMessage(`1`), Method: "initialize"}); err != nil {
		t.Fatal(err)
	}
	if store.loads != 0 {
		t.Fatalf("%d keychain read(s) for a server that wants no sign-in", store.loads)
	}
}

type countingStore struct {
	*memTokenStore
	loads int
}

func (s *countingStore) Load(key string) (Token, bool, error) {
	s.loads++
	return s.memTokenStore.Load(key)
}

// ##mcp add of an OAuth server: the connect says sign-in needed, SignIn
// signs in, the server then connects, and no token is in .rysh/mcp.json.
func TestOAuthManagerSignInKeepsTokenOutOfStoreFile(t *testing.T) {
	f := newFakeOAuthServer(t)
	dir := t.TempDir()
	m := NewManager(sharedtools.NewToolRegistry(), dir)
	m.httpClient = f.client(t)
	def := ServerDef{Name: "remote", Transport: TransportHTTP, URL: f.srv.URL + "/mcp", Source: SourceManual}
	if _, err := m.AddServer(context.Background(), def); !errors.Is(err, ErrSignInNeeded) {
		t.Fatalf("add: err = %v, want ErrSignInNeeded", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := m.SignIn(ctx, "remote", f.browser(t)); err != nil {
		t.Fatalf("sign-in: %v", err)
	}
	if n, err := m.Reconnect(ctx, "remote"); err != nil || n != 1 {
		t.Fatalf("reconnect after sign-in: %d %v", n, err)
	}
	raw, err := os.ReadFile(StorePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"at-1", "rt-1", "cid-1", "Bearer"} {
		if strings.Contains(string(raw), s) {
			t.Fatalf(".rysh/mcp.json carries %q:\n%s", s, raw)
		}
	}
	if err := m.SignOut("remote"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := m.tokens.Load(f.srv.URL + "/mcp"); ok {
		t.Fatal("token kept after sign-out")
	}
}

// A server with its own Authorization header keeps it: no OAuth.
func TestOAuthManagerHeaderServerNoSignIn(t *testing.T) {
	f := newFakeOAuthServer(t)
	m := NewManager(sharedtools.NewToolRegistry(), t.TempDir())
	m.httpClient = f.client(t)
	def := ServerDef{Name: "hdr", Transport: TransportHTTP, URL: f.srv.URL + "/mcp", Source: SourceManual,
		Headers: map[string]string{"Authorization": "Bearer at-1"}}
	if n, err := m.AddServer(context.Background(), def); err != nil || n != 1 {
		t.Fatalf("header server: %d %v", n, err)
	}
	if err := m.SignIn(context.Background(), "hdr", f.browser(t)); err == nil {
		t.Fatal("sign-in offered for a server with its own Authorization header")
	}
}

// The keychain gets the token on stdin only: never on a command line, and
// the tool is named by absolute path.
func TestKeychainTokenOnStdinOnly(t *testing.T) {
	tok := Token{Access: "at-secret-1", Refresh: "rt-secret-1", ClientID: "cid-1", TokenEndpoint: "https://a.example/token", Resource: "https://a.example/mcp"}
	for _, goos := range []string{"darwin", "linux"} {
		var calls []string
		var stdins [][]byte
		saved := map[string][]byte{}
		run := func(path string, args []string, stdin []byte) ([]byte, error) {
			if !strings.HasPrefix(path, "/usr/bin/") {
				t.Errorf("%s: tool %q not by absolute path", goos, path)
			}
			calls = append(calls, path+" "+strings.Join(args, " "))
			stdins = append(stdins, stdin)
			line := path + " " + strings.Join(args, " ") + " " + string(stdin)
			switch {
			case strings.Contains(line, "add-generic-password") || strings.Contains(line, " store "):
				saved[goos] = stdin
				return nil, nil
			case strings.Contains(line, "find-generic-password") || strings.Contains(line, " lookup "):
				return []byte(keychainTestPayload(t, goos, saved[goos])), nil
			}
			return nil, nil
		}
		k := keychainStore{goos: goos, run: run}
		if err := k.Save("https://a.example/mcp", tok); err != nil {
			t.Fatalf("%s save: %v", goos, err)
		}
		got, ok, err := k.Load("https://a.example/mcp")
		if err != nil || !ok || got != tok {
			t.Fatalf("%s load = %+v %v %v", goos, got, ok, err)
		}
		for _, c := range calls {
			if strings.Contains(c, "secret-1") || strings.Contains(c, "a.example") {
				t.Errorf("%s: command line carries the token or the URL: %q", goos, c)
			}
		}
		found := false
		for _, in := range stdins {
			if len(in) > 0 {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: nothing went on stdin", goos)
		}
	}
	if a := keychainAccount("https://a.example/mcp"); a == "" || strings.Contains(a, "a.example") {
		t.Fatalf("account %q", a)
	}
	if err := (keychainStore{goos: "plan9"}).Save("k", tok); err == nil {
		t.Fatal("save on a system with no keychain claimed success")
	}
}

// keychainTestPayload is what the keychain prints for a saved item: the value
// the stdin carried (darwin: the -w argument of the security -i line).
func keychainTestPayload(t *testing.T, goos string, stdin []byte) string {
	t.Helper()
	if goos == "linux" {
		return string(stdin)
	}
	fs := strings.Fields(string(stdin))
	for i, f := range fs {
		if f == "-w" && i+1 < len(fs) {
			return fs[i+1] + "\n"
		}
	}
	t.Fatalf("darwin stdin has no -w value: %q", stdin)
	return ""
}
