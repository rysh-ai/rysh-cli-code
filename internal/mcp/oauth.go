// SPDX-License-Identifier: Apache-2.0

package mcp

// MCP-OAUTH-B (sprint 0.2.30, file 16 I-G2): native OAuth 2.1 sign-in for a
// remote MCP server, per the MCP authorization spec. A server that answers
// 401 is signed in to in the browser:
//
//  1. discovery: the protected resource metadata (RFC 9728) names the
//     authorization server, whose metadata (RFC 8414) gives the endpoints;
//  2. dynamic client registration (RFC 7591);
//  3. authorization code with PKCE S256, on a loopback redirect;
//  4. the token exchange, with the resource indicator (RFC 8707).
//
// The tokens go to the OS keychain (keychain.go), never to .rysh/mcp.json.
// Every OAuth request, and every request that carries a bearer, uses a client
// with no redirects and no proxy from the environment, and an endpoint must
// be https unless it is loopback.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ErrSignInNeeded is a server that wants a sign-in rysh cannot do on its own
// (no token, or the refresh failed): `##mcp login <name>` does it.
var ErrSignInNeeded = errors.New("sign-in needed")

// signInNeededError says which server wants the sign-in and keeps its
// challenge for discovery.
type signInNeededError struct {
	server  string
	wwwAuth string
}

func (e *signInNeededError) Error() string {
	return fmt.Sprintf("mcp server %q needs a sign-in: run ##mcp login %s", e.server, e.server)
}

func (e *signInNeededError) Is(target error) bool { return target == ErrSignInNeeded }

// Token is one server's OAuth grant as kept in the token store.
type Token struct {
	Access        string    `json:"access"`
	Refresh       string    `json:"refresh,omitempty"`
	Expiry        time.Time `json:"expiry,omitempty"`
	ClientID      string    `json:"client_id"`
	TokenEndpoint string    `json:"token_endpoint"`
	Resource      string    `json:"resource"`
}

// TokenStore keeps tokens by key (the server's canonical URL).
type TokenStore interface {
	Load(key string) (Token, bool, error)
	Save(key string, t Token) error
	Delete(key string) error
}

// authMeta is what discovery found for one server.
type authMeta struct {
	Resource              string
	Issuer                string
	AuthorizationEndpoint string
	TokenEndpoint         string
	RegistrationEndpoint  string
	Scope                 string
}

const (
	oauthMaxBody     = 1 << 20
	oauthHTTPTimeout = 30 * time.Second
	signInTimeout    = 5 * time.Minute
)

// canonicalResource is the server URL as the resource indicator: lower-case
// scheme and host, no fragment.
func canonicalResource(serverURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(serverURL))
	if err != nil {
		return "", fmt.Errorf("server url: %w", err)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", fmt.Errorf("server url %q is not an http(s) URL", serverURL)
	}
	u.Host = strings.ToLower(u.Host)
	u.Fragment, u.RawFragment = "", ""
	return u.String(), nil
}

// parseWWWAuthenticate reads resource_metadata and scope from a Bearer
// challenge.
func parseWWWAuthenticate(h string) (resourceMetadata, scope string) {
	h = strings.TrimSpace(h)
	if len(h) < 7 || !strings.EqualFold(h[:7], "Bearer ") {
		return "", ""
	}
	rest := h[7:]
	for rest != "" {
		rest = strings.TrimLeft(rest, " ,")
		eq := strings.IndexByte(rest, '=')
		if eq < 0 {
			break
		}
		key := strings.ToLower(strings.TrimSpace(rest[:eq]))
		rest = rest[eq+1:]
		var val string
		if strings.HasPrefix(rest, `"`) {
			end := strings.IndexByte(rest[1:], '"')
			if end < 0 {
				break
			}
			val, rest = rest[1:1+end], rest[2+end:]
		} else {
			end := strings.IndexByte(rest, ',')
			if end < 0 {
				end = len(rest)
			}
			val, rest = strings.TrimSpace(rest[:end]), rest[end:]
		}
		switch key {
		case "resource_metadata":
			resourceMetadata = val
		case "scope":
			scope = val
		}
	}
	return resourceMetadata, scope
}

// newOAuthHTTPClient is the client every OAuth request uses: no redirects, no
// proxy from the environment.
func newOAuthHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy:               nil,
			ForceAttemptHTTP2:   true,
			TLSHandshakeTimeout: 10 * time.Second,
			MaxIdleConns:        4,
			IdleConnTimeout:     90 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("mcp oauth: redirect refused")
		},
		Timeout: oauthHTTPTimeout,
	}
}

// isLoopbackHost reports whether host (no port) is this machine.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// checkEndpoint refuses an endpoint that is not https, unless its host is
// loopback.
func checkEndpoint(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return fmt.Errorf("mcp oauth: endpoint %q is not a URL", raw)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		if isLoopbackHost(u.Hostname()) {
			return nil
		}
	}
	return fmt.Errorf("mcp oauth: endpoint %q is not https", raw)
}

// getJSON fetches endpoint into v. found is false on a 404.
func getJSON(ctx context.Context, c *http.Client, endpoint string, v any) (found bool, err error) {
	if err := checkEndpoint(endpoint); err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return false, fmt.Errorf("mcp oauth: get %s: %w", endpoint, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("mcp oauth: get %s: HTTP %d", endpoint, resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, oauthMaxBody)).Decode(v); err != nil {
		return false, fmt.Errorf("mcp oauth: read %s: %w", endpoint, err)
	}
	return true, nil
}

// wellKnown is the well-known URLs for name under base's origin, the path
// inserted first (RFC 8414 §3, RFC 9728 §3), then the root.
func wellKnown(base, name string, oidcSuffix bool) []string {
	u, err := url.Parse(base)
	if err != nil {
		return nil
	}
	origin := u.Scheme + "://" + u.Host
	path := strings.TrimRight(u.EscapedPath(), "/")
	var out []string
	if path != "" {
		out = append(out, origin+"/.well-known/"+name+path)
		if oidcSuffix {
			out = append(out, origin+path+"/.well-known/"+name)
		}
	} else {
		out = append(out, origin+"/.well-known/"+name)
	}
	return out
}

// sameOrPrefixResource reports whether the metadata's resource covers res:
// the same URL, or the same origin with a path that is a prefix of res's at a
// segment boundary.
func sameOrPrefixResource(meta, res string) bool {
	m, err := canonicalResource(meta)
	if err != nil {
		return false
	}
	if m == res {
		return true
	}
	mu, err1 := url.Parse(m)
	ru, err2 := url.Parse(res)
	if err1 != nil || err2 != nil || mu.Scheme != ru.Scheme || mu.Host != ru.Host || mu.RawQuery != "" {
		return false
	}
	mp := strings.TrimRight(mu.Path, "/")
	return mp == "" || ru.Path == mp || strings.HasPrefix(ru.Path, mp+"/")
}

// discoverAuth finds the authorization server and its endpoints for serverURL.
func discoverAuth(ctx context.Context, c *http.Client, serverURL, wwwAuth string) (authMeta, error) {
	res, err := canonicalResource(serverURL)
	if err != nil {
		return authMeta{}, err
	}
	rm, scope := parseWWWAuthenticate(wwwAuth)
	cands := wellKnown(res, "oauth-protected-resource", false)
	if u, err := url.Parse(res); err == nil && strings.TrimRight(u.Path, "/") != "" {
		cands = append(cands, u.Scheme+"://"+u.Host+"/.well-known/oauth-protected-resource")
	}
	if rm != "" {
		cands = []string{rm}
	}
	var prm struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
		ScopesSupported      []string `json:"scopes_supported"`
	}
	found := false
	for _, u := range cands {
		ok, err := getJSON(ctx, c, u, &prm)
		if err != nil {
			return authMeta{}, err
		}
		if ok {
			found = true
			break
		}
	}
	if !found {
		return authMeta{}, errors.New("mcp oauth: the server publishes no protected resource metadata")
	}
	if !sameOrPrefixResource(prm.Resource, res) {
		return authMeta{}, fmt.Errorf("mcp oauth: the metadata is for %q, not %q", prm.Resource, res)
	}
	if len(prm.AuthorizationServers) == 0 {
		return authMeta{}, errors.New("mcp oauth: the metadata names no authorization server")
	}
	as := prm.AuthorizationServers[0]
	if err := checkEndpoint(as); err != nil {
		return authMeta{}, err
	}
	var asm struct {
		Issuer                        string   `json:"issuer"`
		AuthorizationEndpoint         string   `json:"authorization_endpoint"`
		TokenEndpoint                 string   `json:"token_endpoint"`
		RegistrationEndpoint          string   `json:"registration_endpoint"`
		CodeChallengeMethodsSupported []string `json:"code_challenge_methods_supported"`
	}
	found = false
	asCands := append(wellKnown(as, "oauth-authorization-server", false), wellKnown(as, "openid-configuration", true)...)
	for _, u := range asCands {
		ok, err := getJSON(ctx, c, u, &asm)
		if err != nil {
			return authMeta{}, err
		}
		if ok {
			found = true
			break
		}
	}
	if !found {
		return authMeta{}, fmt.Errorf("mcp oauth: authorization server %q publishes no metadata", as)
	}
	if strings.TrimRight(asm.Issuer, "/") != strings.TrimRight(as, "/") {
		return authMeta{}, fmt.Errorf("mcp oauth: issuer %q is not the authorization server %q", asm.Issuer, as)
	}
	s256 := false
	for _, m := range asm.CodeChallengeMethodsSupported {
		if m == "S256" {
			s256 = true
		}
	}
	if !s256 {
		return authMeta{}, errors.New("mcp oauth: the authorization server does not offer PKCE S256")
	}
	for _, ep := range []string{asm.AuthorizationEndpoint, asm.TokenEndpoint} {
		if err := checkEndpoint(ep); err != nil {
			return authMeta{}, err
		}
	}
	if asm.RegistrationEndpoint != "" {
		if err := checkEndpoint(asm.RegistrationEndpoint); err != nil {
			return authMeta{}, err
		}
	}
	if scope == "" {
		scope = strings.Join(prm.ScopesSupported, " ")
	}
	return authMeta{
		Resource: res, Issuer: asm.Issuer, AuthorizationEndpoint: asm.AuthorizationEndpoint,
		TokenEndpoint: asm.TokenEndpoint, RegistrationEndpoint: asm.RegistrationEndpoint, Scope: scope,
	}, nil
}

// SignIn runs the browser sign-in for one server.
type SignIn struct {
	Client  *http.Client
	Store   TokenStore
	Open    func(authURL string) error // shows the sign-in page (the browser, or a link in the pane)
	Timeout time.Duration              // how long to wait for the browser (default 5m)
}

// randomString is n random bytes, base64url without padding.
func randomString(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Run signs in to serverURL and saves the token. wwwAuth is the 401's
// WWW-Authenticate header ("" = not known).
func (s SignIn) Run(ctx context.Context, serverURL, wwwAuth string) (Token, error) {
	c := s.Client
	if c == nil {
		c = newOAuthHTTPClient()
	}
	if s.Store == nil || s.Open == nil {
		return Token{}, errors.New("mcp oauth: sign-in has no token store or no way to open the page")
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = signInTimeout
	}
	meta, err := discoverAuth(ctx, c, serverURL, wwwAuth)
	if err != nil {
		return Token{}, err
	}
	if meta.RegistrationEndpoint == "" {
		return Token{}, errors.New("mcp oauth: the authorization server offers no client registration, so rysh cannot sign in to it")
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return Token{}, fmt.Errorf("mcp oauth: loopback listener: %w", err)
	}
	redirect := fmt.Sprintf("http://127.0.0.1:%d/callback", ln.Addr().(*net.TCPAddr).Port)

	clientID, err := registerClient(ctx, c, meta.RegistrationEndpoint, redirect)
	if err != nil {
		ln.Close()
		return Token{}, err
	}
	verifier, err := randomString(32)
	if err != nil {
		ln.Close()
		return Token{}, err
	}
	state, err := randomString(24)
	if err != nil {
		ln.Close()
		return Token{}, err
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	type result struct {
		code string
		err  error
	}
	done := make(chan result, 1)
	send := func(r result) {
		select {
		case done <- r:
		default:
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
			http.Error(w, "rysh: this sign-in page does not match the one rysh opened. Run ##mcp login again.", http.StatusBadRequest)
			send(result{err: errors.New("mcp oauth: the sign-in answer did not match (state)")})
			return
		}
		if e := q.Get("error"); e != "" {
			http.Error(w, "rysh: the sign-in was refused.", http.StatusBadRequest)
			send(result{err: fmt.Errorf("mcp oauth: the sign-in was refused: %s", oauthErrorCode(e))})
			return
		}
		code := q.Get("code")
		if code == "" {
			http.Error(w, "rysh: the sign-in answer has no code.", http.StatusBadRequest)
			send(result{err: errors.New("mcp oauth: the sign-in answer has no code")})
			return
		}
		_, _ = io.WriteString(w, "rysh: signed in. You can close this tab.\n")
		send(result{code: code})
	})
	hs := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = hs.Serve(ln) }()
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
	}()

	au, err := url.Parse(meta.AuthorizationEndpoint)
	if err != nil {
		return Token{}, err
	}
	q := au.Query()
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirect)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("state", state)
	q.Set("resource", meta.Resource)
	if meta.Scope != "" {
		q.Set("scope", meta.Scope)
	}
	au.RawQuery = q.Encode()
	if err := s.Open(au.String()); err != nil {
		return Token{}, fmt.Errorf("mcp oauth: open the sign-in page: %w", err)
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var r result
	select {
	case <-ctx.Done():
		return Token{}, ctx.Err()
	case <-timer.C:
		return Token{}, errors.New("mcp oauth: no sign-in in time")
	case r = <-done:
	}
	if r.err != nil {
		return Token{}, r.err
	}

	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {r.code},
		"redirect_uri":  {redirect},
		"client_id":     {clientID},
		"code_verifier": {verifier},
		"resource":      {meta.Resource},
	}
	tok, err := tokenRequest(ctx, c, meta.TokenEndpoint, form)
	if err != nil {
		return Token{}, err
	}
	tok.ClientID, tok.TokenEndpoint, tok.Resource = clientID, meta.TokenEndpoint, meta.Resource
	if err := s.Store.Save(meta.Resource, tok); err != nil {
		return tok, fmt.Errorf("mcp oauth: signed in, but the token was not kept: %w", err)
	}
	return tok, nil
}

// registerClient registers rysh as a public client (RFC 7591) and returns its
// client id.
func registerClient(ctx context.Context, c *http.Client, endpoint, redirect string) (string, error) {
	body, _ := json.Marshal(map[string]any{
		"client_name":                "rysh",
		"redirect_uris":              []string{redirect},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(body)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return "", fmt.Errorf("mcp oauth: client registration: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("mcp oauth: client registration: HTTP %d", resp.StatusCode)
	}
	var out struct {
		ClientID string `json:"client_id"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, oauthMaxBody)).Decode(&out); err != nil || out.ClientID == "" {
		return "", errors.New("mcp oauth: client registration returned no client id")
	}
	return out.ClientID, nil
}

// oauthErrorCode is an OAuth error code safe to show: letters, digits and _
// only, at most 64 characters. A description is never shown, as it may
// repeat the grant.
func oauthErrorCode(s string) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= 64 {
			break
		}
		if r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "unknown_error"
	}
	return b.String()
}

// tokenRequest posts form to the token endpoint and reads the grant.
func tokenRequest(ctx context.Context, c *http.Client, endpoint string, form url.Values) (Token, error) {
	if err := checkEndpoint(endpoint); err != nil {
		return Token{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return Token{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return Token{}, fmt.Errorf("mcp oauth: token request: %w", err)
	}
	defer resp.Body.Close()
	var out struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int64  `json:"expires_in"`
		Error        string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, oauthMaxBody)).Decode(&out)
	if resp.StatusCode != http.StatusOK {
		code := "HTTP " + fmt.Sprint(resp.StatusCode)
		if out.Error != "" {
			code = oauthErrorCode(out.Error)
		}
		return Token{}, fmt.Errorf("mcp oauth: the token endpoint refused: %s", code)
	}
	if out.AccessToken == "" {
		return Token{}, errors.New("mcp oauth: the token endpoint returned no access token")
	}
	if out.TokenType != "" && !strings.EqualFold(out.TokenType, "Bearer") {
		return Token{}, fmt.Errorf("mcp oauth: token type %q is not Bearer", oauthErrorCode(out.TokenType))
	}
	tok := Token{Access: out.AccessToken, Refresh: out.RefreshToken}
	if out.ExpiresIn > 0 {
		tok.Expiry = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second)
	}
	return tok, nil
}

// refreshGrant trades tok's refresh token for a new token. A grant with no
// new refresh token keeps the old one.
func refreshGrant(ctx context.Context, c *http.Client, tok Token) (Token, error) {
	if tok.Refresh == "" {
		return Token{}, errors.New("mcp oauth: no refresh token")
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {tok.Refresh},
		"client_id":     {tok.ClientID},
		"resource":      {tok.Resource},
	}
	nt, err := tokenRequest(ctx, c, tok.TokenEndpoint, form)
	if err != nil {
		return Token{}, err
	}
	if nt.Refresh == "" {
		nt.Refresh = tok.Refresh
	}
	nt.ClientID, nt.TokenEndpoint, nt.Resource = tok.ClientID, tok.TokenEndpoint, tok.Resource
	return nt, nil
}

// oauthAuth is the bearer side of the HTTP transport. The token store is read
// only after the server first answers 401, so a server that wants no sign-in
// never touches the keychain. A refused token is refreshed once; when
// neither works the answer is ErrSignInNeeded.
type oauthAuth struct {
	store  TokenStore
	key    string
	client *http.Client // no redirects, no env proxy: it carries the bearer

	mu            sync.Mutex
	loaded        bool
	tok           Token
	refreshedFrom string // the access token last refreshed away from
}

func newOAuthAuth(store TokenStore, serverURL string, c *http.Client) *oauthAuth {
	key, err := canonicalResource(serverURL)
	if err != nil {
		key = serverURL
	}
	return &oauthAuth{store: store, key: key, client: c}
}

// bearer is the access token to send now ("" = none known yet).
func (a *oauthAuth) bearer() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.tok.Access
}

// onUnauthorized decides the next bearer after the server refused sent.
func (a *oauthAuth) onUnauthorized(ctx context.Context, name, sent, wwwAuth string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	need := &signInNeededError{server: name, wwwAuth: wwwAuth}
	if !a.loaded {
		a.loaded = true
		t, ok, err := a.store.Load(a.key)
		if err != nil {
			return "", fmt.Errorf("mcp oauth: read the token store: %w", err)
		}
		if ok {
			a.tok = t
		}
	}
	if a.tok.Access == "" {
		return "", need
	}
	if sent != a.tok.Access {
		return a.tok.Access, nil
	}
	if a.tok.Refresh == "" || a.refreshedFrom == sent {
		return "", need
	}
	a.refreshedFrom = sent
	nt, err := refreshGrant(ctx, a.client, a.tok)
	if err != nil {
		return "", need
	}
	a.tok = nt
	if err := a.store.Save(a.key, nt); err != nil {
		return "", fmt.Errorf("mcp oauth: keep the refreshed token: %w", err)
	}
	return nt.Access, nil
}

// newTokenStore is the token store a new Manager uses: the OS keychain.
// Tests swap it for one in memory (main_test.go).
var newTokenStore = func() TokenStore { return newKeychainStore() }

// hasAuthHeader reports whether headers set Authorization (any case).
func hasAuthHeader(h map[string]string) bool {
	for k := range h {
		if strings.EqualFold(strings.TrimSpace(k), "Authorization") {
			return true
		}
	}
	return false
}

// oauthHTTPClient is the OAuth client for this manager: no redirects, no env
// proxy, with the TLS settings of the manager's own client.
func (m *Manager) oauthHTTPClient() *http.Client {
	c := newOAuthHTTPClient()
	if tr, ok := m.httpClient.Transport.(*http.Transport); ok && tr.TLSClientConfig != nil {
		c.Transport.(*http.Transport).TLSClientConfig = tr.TLSClientConfig.Clone()
	}
	return c
}

// oauthDef is the stored http definition of name that may sign in.
func (m *Manager) oauthDef(name string) (ServerDef, error) {
	m.mu.Lock()
	st, ok := m.servers[name]
	m.mu.Unlock()
	var def ServerDef
	if ok {
		def = st.def
	} else {
		defs, err := LoadStore(m.workDir)
		if err != nil {
			return def, err
		}
		for _, d := range defs {
			if d.Name == name {
				def, ok = d, true
				break
			}
		}
		if !ok {
			return def, fmt.Errorf("no MCP server named %q", name)
		}
	}
	if def.Transport != TransportHTTP {
		return def, fmt.Errorf("%q is a %s server: only http servers sign in", name, def.Transport)
	}
	if hasAuthHeader(def.Headers) {
		return def, fmt.Errorf("%q sends its own Authorization header: no sign-in", name)
	}
	if m.tokens == nil {
		return def, errors.New("no token store on this system")
	}
	return def, nil
}

// SignIn runs the browser sign-in for the http server name and keeps the
// token; open shows the sign-in page. The server's approval (MC-4) is checked
// first: a server the user has not approved is not signed in to.
func (m *Manager) SignIn(ctx context.Context, name string, open func(authURL string) error) error {
	def, err := m.oauthDef(name)
	if err != nil {
		return err
	}
	if ok, why := trusted(m.workDir, def); !ok {
		return fmt.Errorf("not signed in: %s", why)
	}
	_, err = SignIn{Client: m.oauthHTTPClient(), Store: m.tokens, Open: open}.Run(ctx, def.URL, "")
	return err
}

// SignOut forgets the server's OAuth token.
func (m *Manager) SignOut(name string) error {
	def, err := m.oauthDef(name)
	if err != nil {
		return err
	}
	key, err := canonicalResource(def.URL)
	if err != nil {
		return err
	}
	return m.tokens.Delete(key)
}
