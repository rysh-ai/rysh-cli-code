// SPDX-License-Identifier: Apache-2.0

package web

// Design 120 S2: local ports. The web UI lists the TCP listeners the
// session's panes own and can forward one to another device, on its own
// origin (its own listener port), never under the rysh UI origin. A forward
// is reached with a capability in a host-only cookie (B-6); cookies ignore
// ports, so every forward strips every rysh forward cookie both ways (B-6a).

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/ownports"
	"github.com/rysh-ai/rysh-cli-code/internal/paneports"
)

// upstreamApp is a pane's dev server: it reports the cookies it received and
// tries to set one of rysh's forward cookies next to its own.
func upstreamApp(t *testing.T) (port int) {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "rysh_fwd_evil", Value: "1"})
		http.SetCookie(w, &http.Cookie{Name: "app", Value: "2"})
		fmt.Fprintf(w, "cookies=%s", r.Header.Get("Cookie"))
	}))
	t.Cleanup(ts.Close)
	u, _ := url.Parse(ts.URL)
	port, _ = strconv.Atoi(u.Port())
	return port
}

// portsServer is a two-door server whose pane p1 owns the listeners rows
// returns (a fake scan: no ps or lsof in unit tests).
func portsServer(t *testing.T, rows func() []paneports.Listener) (s *Server, private, shared int, creds *Credentials) {
	t.Helper()
	// forwardCheckEvery is 50ms for the whole package, set once in TestMain:
	// swapping it here raced the previous server's watchForwards (0.2.24 -race).
	s, private, shared, creds = startTwoDoorServerS(t)
	s.SetPortRoots(func() map[string]int { return map[string]int{"p1": 100} })
	s.SetPortScanner(func(roots map[string]int) ([]paneports.Listener, error) {
		if roots["p1"] != 100 {
			return nil, fmt.Errorf("roots = %v", roots)
		}
		return rows(), nil
	})
	return s, private, shared, creds
}

func scopedJWT(t *testing.T, s *Server, creds *Credentials, scopes []string) (token, id string) {
	t.Helper()
	dev, err := s.devices().Grant("phone", "", "test", "", scopes)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := signDeviceJWT(creds.SigningKey(), creds.Username, dev.ID, time.Now(), AccessTokenTTL)
	if err != nil {
		t.Fatal(err)
	}
	return tok, dev.ID
}

type forwardReply struct {
	Forward struct {
		ID         string `json:"id"`
		Port       int    `json:"port"`
		ListenPort int    `json:"listen_port"`
		URL        string `json:"url"`
	} `json:"forward"`
	Error string `json:"error"`
}

func openForward(t *testing.T, shared, port int, token string, hdr map[string]string) (int, forwardReply) {
	t.Helper()
	code, body := reachDo(t, http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/api/ports/forward", shared), token,
		fmt.Sprintf(`{"port":%d}`, port), hdr)
	var r forwardReply
	_ = json.Unmarshal([]byte(body), &r)
	return code, r
}

var noRedirect = &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

// enterForward follows the forward's one-time link and returns its cookie.
func enterForward(t *testing.T, link string) *http.Cookie {
	t.Helper()
	resp, err := noRedirect.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("forward link = %d, want 303 to /", resp.StatusCode)
	}
	cs := resp.Cookies()
	if len(cs) != 1 || !strings.HasPrefix(cs[0].Name, forwardCookiePrefix) {
		t.Fatalf("forward link set cookies %v, want one %s* cookie", cs, forwardCookiePrefix)
	}
	return cs[0]
}

func forwardGet(t *testing.T, listenPort int, cookies ...*http.Cookie) (int, string, []*http.Cookie) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/page", listenPort), nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Cookies()
}

func listening(port int) bool {
	c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 300*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func waitClosed(t *testing.T, port int, why string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !listening(port) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("forward listener :%d still open after %s", port, why)
}

// The list needs the ports scope and shows pane-owned listeners only (the
// scan decides ownership; paneports tests the tree walk).
func TestPortsAPINeedsThePortsScope(t *testing.T) {
	up := upstreamApp(t)
	s, _, shared, creds := portsServer(t, func() []paneports.Listener {
		return []paneports.Listener{{Port: up, Addr: "127.0.0.1", Pane: "p1", PID: 110, Command: "node"}}
	})
	api := fmt.Sprintf("http://127.0.0.1:%d/api/ports", shared)

	full, _ := scopedJWT(t, s, creds, allRemoteScopes)
	code, body := reachDo(t, http.MethodGet, api, full, "", nil)
	if code != http.StatusOK || !strings.Contains(body, fmt.Sprintf(`"port":%d`, up)) ||
		!strings.Contains(body, fmt.Sprintf(`"url":"http://localhost:%d"`, up)) {
		t.Fatalf("GET /api/ports with the ports scope = %d %s", code, body)
	}
	viewOnly, _ := scopedJWT(t, s, creds, []string{"view", "control", "browser"})
	if code, body := reachDo(t, http.MethodGet, api, viewOnly, "", nil); code != http.StatusForbidden || !strings.Contains(body, `"need":"ports"`) {
		t.Fatalf("GET /api/ports without the ports scope = %d %s, want 403 need ports", code, body)
	}
	if code, _ := reachDo(t, http.MethodGet, api, "", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("GET /api/ports with no login = %d, want 401", code)
	}
}

// A forward is refused while policy browser.port_forward is off, for a port
// not in the pane list, for one of the session's own listeners, for a
// listener not on loopback, for a device without the ports scope, and for a
// request that came through a proxy (S2 forwards need a direct route).
func TestPortForwardRefusals(t *testing.T) {
	up := upstreamApp(t)
	own := freePort(t)
	unown := ownports.Register(own)
	t.Cleanup(unown)
	s, _, shared, creds := portsServer(t, func() []paneports.Listener {
		return []paneports.Listener{
			{Port: up, Addr: "127.0.0.1", Pane: "p1", PID: 110, Command: "node"},
			{Port: own, Addr: "127.0.0.1", Pane: "p1", PID: 110, Command: "rysh"},
			{Port: 8081, Addr: "192.168.1.20", Pane: "p1", PID: 111, Command: "node"},
		}
	})
	full, _ := scopedJWT(t, s, creds, allRemoteScopes)

	if code, r := openForward(t, shared, up, full, nil); code != http.StatusForbidden || !strings.Contains(r.Error, "port_forward") {
		t.Fatalf("forward with the policy off = %d %+v, want 403 naming browser.port_forward", code, r)
	}
	s.SetPortForward(true)
	for _, c := range []struct {
		name string
		port int
		tok  string
		hdr  map[string]string
		want int
	}{
		{"not in the pane list", 5432, full, nil, http.StatusNotFound},
		{"own listener", own, full, nil, http.StatusForbidden},
		{"not on loopback", 8081, full, nil, http.StatusUnprocessableEntity},
		{"through a proxy", up, full, map[string]string{"X-Forwarded-For": "203.0.113.9"}, http.StatusBadRequest},
	} {
		if code, r := openForward(t, shared, c.port, c.tok, c.hdr); code != c.want || r.Forward.ID != "" {
			t.Errorf("%s: forward = %d %+v, want %d and no forward", c.name, code, r, c.want)
		}
	}
	noPorts, _ := scopedJWT(t, s, creds, []string{"view", "control", "files", "browser"})
	if code, _ := openForward(t, shared, up, noPorts, nil); code != http.StatusForbidden {
		t.Errorf("forward without the ports scope = %d, want 403", code)
	}
	if got := s.Forwards(); len(got) != 0 {
		t.Fatalf("refused forwards left %d open", len(got))
	}
}

// B-6 / B-6a: the forward is its own origin, entered once through a one-time
// link that sets a host-only, HttpOnly, SameSite=Strict cookie valid for that
// forward only; no rysh forward cookie reaches the app or comes back from it.
func TestPortForwardOriginAndCookies(t *testing.T) {
	upA, upB := upstreamApp(t), upstreamApp(t)
	s, private, shared, creds := portsServer(t, func() []paneports.Listener {
		return []paneports.Listener{
			{Port: upA, Addr: "127.0.0.1", Pane: "p1", PID: 110, Command: "node"},
			{Port: upB, Addr: "*", Pane: "p1", PID: 111, Command: "vite"},
		}
	})
	s.SetPortForward(true)
	full, _ := scopedJWT(t, s, creds, allRemoteScopes)

	code, a := openForward(t, shared, upA, full, nil)
	if code != http.StatusOK || a.Forward.ID == "" {
		t.Fatalf("forward A = %d %+v", code, a)
	}
	if lp := a.Forward.ListenPort; lp == 0 || lp == shared || lp == private || lp == upA {
		t.Fatalf("forward A listens on %d (shared %d, private %d, app %d): want its own origin", lp, shared, private, upA)
	}
	if !ownports.Has(a.Forward.ListenPort) {
		t.Error("the forward listener is not in ownports: a pane browser could open it (B-4)")
	}
	link, err := url.Parse(a.Forward.URL)
	if err != nil || link.Port() != strconv.Itoa(a.Forward.ListenPort) {
		t.Fatalf("forward link %q does not name the forward's own port", a.Forward.URL)
	}
	link.Host = net.JoinHostPort("127.0.0.1", link.Port())

	if code, _, _ := forwardGet(t, a.Forward.ListenPort); code != http.StatusForbidden {
		t.Fatalf("forward with no cookie = %d, want 403", code)
	}
	ca := enterForward(t, link.String())
	if !ca.HttpOnly || ca.SameSite != http.SameSiteStrictMode || ca.Domain != "" || ca.Path != "/" {
		t.Fatalf("forward cookie %+v: want HttpOnly, SameSite=Strict, host-only, Path=/", ca)
	}
	if resp, err := noRedirect.Get(link.String()); err != nil {
		t.Fatal(err)
	} else if resp.Body.Close(); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("forward link used twice = %d, want 403 (one-time)", resp.StatusCode)
	}

	other := &http.Cookie{Name: forwardCookiePrefix + "zz", Value: "x"}
	app := &http.Cookie{Name: "app", Value: "1"}
	code, body, back := forwardGet(t, a.Forward.ListenPort, ca, other, app)
	if code != http.StatusOK || body != "cookies=app=1" {
		t.Fatalf("forward A with its cookie = %d %q, want 200 and the app seeing only app=1 (B-6a)", code, body)
	}
	names := []string{}
	for _, c := range back {
		names = append(names, c.Name)
	}
	if strings.Join(names, ",") != "app" {
		t.Fatalf("cookies the app set through the forward = %v, want only app (B-6a)", names)
	}

	code, b := openForward(t, shared, upB, full, nil)
	if code != http.StatusOK || b.Forward.ListenPort == a.Forward.ListenPort {
		t.Fatalf("forward B = %d %+v", code, b)
	}
	if code, _, _ := forwardGet(t, b.Forward.ListenPort, ca); code != http.StatusForbidden {
		t.Fatalf("forward B with forward A's cookie = %d, want 403", code)
	}
}

// Forwards close on revoke, when the port leaves the pane list (the pane
// closed or the app stopped), when policy turns forwarding off, and on an
// explicit close.
func TestPortForwardsClose(t *testing.T) {
	up := upstreamApp(t)
	// present is read by the scanner on the server's watchForwards goroutine:
	// a plain bool raced the test's write (0.2.24 PATH 2 -race).
	var present atomic.Bool
	present.Store(true)
	s, _, shared, creds := portsServer(t, func() []paneports.Listener {
		if !present.Load() {
			return nil
		}
		return []paneports.Listener{{Port: up, Addr: "127.0.0.1", Pane: "p1", PID: 110, Command: "node"}}
	})
	s.SetPortForward(true)

	dev, devID := scopedJWT(t, s, creds, allRemoteScopes)
	_, f := openForward(t, shared, up, dev, nil)
	if f.Forward.ListenPort == 0 {
		t.Fatalf("forward = %+v", f)
	}
	if _, err := s.DeviceAdmin().Revoke(devID); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, f.Forward.ListenPort, "its device was revoked")

	full, _ := scopedJWT(t, s, creds, allRemoteScopes)
	_, f = openForward(t, shared, up, full, nil)
	if code, _ := reachDo(t, http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/api/ports/close", shared), full,
		fmt.Sprintf(`{"id":%q}`, f.Forward.ID), nil); code != http.StatusOK {
		t.Fatalf("close = %d", code)
	}
	waitClosed(t, f.Forward.ListenPort, "an explicit close")
	if ownports.Has(f.Forward.ListenPort) {
		t.Error("a closed forward is still in ownports")
	}

	_, f = openForward(t, shared, up, full, nil)
	s.SetPortForward(false)
	waitClosed(t, f.Forward.ListenPort, "policy turned forwarding off")

	s.SetPortForward(true)
	_, f = openForward(t, shared, up, full, nil)
	present.Store(false)
	waitClosed(t, f.Forward.ListenPort, "the port left the pane list")
	if len(s.Forwards()) != 0 {
		t.Fatalf("Forwards = %+v, want none", s.Forwards())
	}
}

// B-6: the rysh UI is cookie-free on both doors. Its token lives in
// localStorage, so there is no cookie for a forwarded app to read.
func TestUIResponsesSetNoCookie(t *testing.T) {
	s, private, shared, creds := portsServer(t, func() []paneports.Listener { return nil })
	tok, _ := scopedJWT(t, s, creds, allRemoteScopes)
	for _, c := range []struct {
		method, path, token, body string
		port                      int
		hdr                       map[string]string
	}{
		{"GET", "/", "", "", shared, nil},
		{"GET", "/health", "", "", shared, nil},
		{"GET", "/api/auth/status", "", "", shared, nil},
		{"POST", "/api/auth/login", "", `{"username":"halil","password":"wrong"}`, shared, nil},
		{"POST", "/api/auth/login", "", `{"username":"halil","password":"s3cret","device_name":"phone"}`, shared, nil},
		{"GET", "/api/devices", tok, "", shared, nil},
		{"GET", "/api/ports", tok, "", shared, nil},
		{"GET", "/api/env", tok, "", shared, nil},
		{"GET", "/", "", "", private, headerMap(controlSecretHeaders())},
		{"GET", "/api/env", "", "", private, headerMap(controlSecretHeaders())},
	} {
		req, _ := http.NewRequest(c.method, fmt.Sprintf("http://127.0.0.1:%d%s", c.port, c.path), strings.NewReader(c.body))
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		if c.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range c.hdr {
			req.Header.Set(k, v)
		}
		resp, err := noRedirect.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if sc := resp.Header.Values("Set-Cookie"); len(sc) != 0 {
			t.Errorf("%s %s on :%d set a cookie %v: the UI must stay cookie-free (B-6)", c.method, c.path, c.port, sc)
		}
	}
}

func headerMap(h http.Header) map[string]string {
	m := map[string]string{}
	for k := range h {
		m[k] = h.Get(k)
	}
	return m
}

// security-lead ledger 1296 D-1: every forward is bound to the device that
// opened it, so revoking that device closes it. A forward with no device
// (the owner door, or a direct call with "") is refused.
func TestPortForwardNeedsADevice(t *testing.T) {
	up := upstreamApp(t)
	s, private, shared, creds := portsServer(t, func() []paneports.Listener {
		return []paneports.Listener{{Port: up, Addr: "127.0.0.1", Pane: "p1", PID: 110, Command: "node"}}
	})
	s.SetPortForward(true)

	if f, err := s.OpenForward(up, "", ""); err == nil {
		t.Errorf("OpenForward with no device = %+v, want refused", f)
	}
	code, body := reachDo(t, http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/api/ports/forward", private), "",
		fmt.Sprintf(`{"port":%d}`, up), headerMap(controlSecretHeaders()))
	if code != http.StatusForbidden {
		t.Errorf("forward from the owner door (no device) = %d %s, want 403", code, body)
	}
	if strings.Contains(body, forwardEntryPath) {
		t.Errorf("the owner door's refusal carries a one-time link: %s", body)
	}
	if got := s.Forwards(); len(got) != 0 {
		for _, f := range got {
			_ = s.CloseForward(f.ID)
		}
		t.Fatalf("%d forward(s) with no device are open", len(got))
	}

	full, devID := scopedJWT(t, s, creds, allRemoteScopes)
	code, r := openForward(t, shared, up, full, nil)
	if code != http.StatusOK || r.Forward.ID == "" {
		t.Fatalf("forward by a ports-scope device = %d %+v, want 200", code, r)
	}
	for _, f := range s.Forwards() {
		if f.Device != devID {
			t.Fatalf("forward %s is bound to device %q, want %s", f.ID, f.Device, devID)
		}
	}
	if _, err := s.DeviceAdmin().Revoke(devID); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, r.Forward.ListenPort, "its device was revoked")
}

// LOW-2 (security-lead-rysh-code 15085): only the device that opened a
// forward, an admin device, the owner door or the pane (host) may close it.
// Another ports-scope device may not close someone else's forward.
func TestPortForwardCloseOnlyByOpenerOrAdmin(t *testing.T) {
	up := upstreamApp(t)
	s, private, shared, creds := portsServer(t, func() []paneports.Listener {
		return []paneports.Listener{{Port: up, Addr: "127.0.0.1", Pane: "p1", PID: 110, Command: "node"}}
	})
	s.SetPortForward(true)
	closeVia := func(door int, token, id string, hdr map[string]string) (int, string) {
		return reachDo(t, http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/api/ports/close", door), token,
			fmt.Sprintf(`{"id":%q}`, id), hdr)
	}
	ports := []string{"view", "ports"}

	opener, _ := scopedJWT(t, s, creds, ports)
	other, _ := scopedJWT(t, s, creds, ports)
	admin, _ := scopedJWT(t, s, creds, []string{"view", "ports", "admin"})

	_, f := openForward(t, shared, up, opener, nil)
	if f.Forward.ID == "" {
		t.Fatalf("forward = %+v", f)
	}
	if code, body := closeVia(shared, other, f.Forward.ID, nil); code != http.StatusForbidden {
		t.Errorf("close by another ports-scope device = %d %s, want 403", code, body)
	}
	if !listening(f.Forward.ListenPort) {
		t.Fatal("another device's refused close still closed the forward")
	}
	if code, body := closeVia(shared, opener, f.Forward.ID, nil); code != http.StatusOK {
		t.Errorf("close by its opener = %d %s, want 200", code, body)
	}
	waitClosed(t, f.Forward.ListenPort, "its opener closed it")

	_, f = openForward(t, shared, up, opener, nil)
	if code, body := closeVia(shared, admin, f.Forward.ID, nil); code != http.StatusOK {
		t.Errorf("close by an admin device = %d %s, want 200", code, body)
	}
	waitClosed(t, f.Forward.ListenPort, "an admin device closed it")

	_, f = openForward(t, shared, up, opener, nil)
	if code, body := closeVia(private, "", f.Forward.ID, headerMap(controlSecretHeaders())); code != http.StatusOK {
		t.Errorf("close from the owner door = %d %s, want 200", code, body)
	}
	waitClosed(t, f.Forward.ListenPort, "the owner door closed it")

	_, f = openForward(t, shared, up, opener, nil)
	if err := s.CloseForward(f.Forward.ID); err != nil {
		t.Errorf("close from the pane (host) = %v, want nil", err)
	}
	waitClosed(t, f.Forward.ListenPort, "the pane closed it")

	if code, _ := closeVia(shared, other, "nosuchid", nil); code != http.StatusNotFound {
		t.Errorf("close of an unknown id = %d, want 404", code)
	}
}
