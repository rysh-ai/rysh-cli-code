// SPDX-License-Identifier: Apache-2.0

package web

// Design 119 S2 (r5, no Tailscale): the opt-in lan door with its
// session-made certificate, GET /api/routes, and the host-made pairing code.
// Real listeners, a real login file, a real registry.

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var lanRules = RemoteRules{RequireDeviceApproval: true, MaxScope: allRemoteScopes, LAN: true}

// pinnedClient trusts exactly the certificate whose SHA-256 is fp (hex), the
// way a client that learned the pin from a pairing link does.
func pinnedClient(fp string) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true, // replaced by the pin check below
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("no certificate")
			}
			sum := sha256.Sum256(raw[0])
			if hex.EncodeToString(sum[:]) != fp {
				return errors.New("pin mismatch")
			}
			return nil
		},
	}}}
}

func (x *reachFixture) startLAN(t *testing.T) (port int, fp string) {
	t.Helper()
	x.s.SetRemoteRules(lanRules)
	port = freePort(t)
	if err := x.s.StartLAN("127.0.0.1", port); err != nil {
		t.Fatalf("StartLAN: %v", err)
	}
	fp = x.s.LANFingerprint()
	if len(fp) != 64 {
		t.Fatalf("LANFingerprint = %q, want 64 hex digits", fp)
	}
	return port, fp
}

func lanGet(t *testing.T, c *http.Client, url, token string) (int, error) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

// Off by default: with no policy yes the lan door does not open, and a
// broken policy (the narrowest rules) opens none either.
func TestLANDoorOffUnlessPolicyAllows(t *testing.T) {
	x := startReachServer(t)
	port := freePort(t)
	if err := x.s.StartLAN("127.0.0.1", port); err == nil {
		t.Fatal("StartLAN opened with the default rules (lan off)")
	}
	x.s.SetRemoteRules(RemoteRules{RequireDeviceApproval: true, MaxScope: []string{"view"}})
	if err := x.s.StartLAN("127.0.0.1", port); err == nil {
		t.Fatal("StartLAN opened under the narrowest (broken-policy) rules")
	}
	if _, p := x.s.LANAddr(); p != 0 || x.s.LANFingerprint() != "" {
		t.Fatalf("a refused lan door reports %d %q", p, x.s.LANFingerprint())
	}
}

// The lan door is a bind on this network only: a public address is refused
// before anything listens.
func TestLANDoorRefusesAPublicBind(t *testing.T) {
	x := startReachServer(t)
	x.s.SetRemoteRules(lanRules)
	for _, h := range []string{"8.8.8.8", "2001:4860:4860::8888", "example.com"} {
		if err := x.s.StartLAN(h, freePort(t)); err == nil || !strings.Contains(err.Error(), "LAN") {
			t.Errorf("StartLAN(%s) = %v, want a refusal naming the LAN", h, err)
		}
	}
}

// TLS with the session's own certificate; the login gate is the shared
// door's: health is public, session data needs an approved device.
func TestLANDoorServesTLSBehindTheLogin(t *testing.T) {
	x := startReachServer(t)
	port, fp := x.startLAN(t)
	base := fmt.Sprintf("https://127.0.0.1:%d", port)
	c := pinnedClient(fp)
	if code, err := lanGet(t, c, base+"/health", ""); err != nil || code != http.StatusOK {
		t.Fatalf("lan /health = %d %v", code, err)
	}
	if code, _ := lanGet(t, c, base+"/api/env", ""); code != http.StatusUnauthorized {
		t.Fatalf("lan /api/env without a login = %d, want 401", code)
	}
	r := x.approved(t, "view")
	if code, _ := lanGet(t, c, base+"/api/env", r.Token); code != http.StatusOK {
		t.Fatalf("lan /api/env with an approved device = %d, want 200", code)
	}
	// A wrong pin never reaches the server (R-5 on the client side).
	if _, err := lanGet(t, pinnedClient(strings.Repeat("0", 64)), base+"/health", ""); err == nil {
		t.Fatal("a client pinning another fingerprint connected")
	}
	// No plain-HTTP answer on the lan port.
	if resp, err := (&http.Client{Timeout: 3 * time.Second}).Get(fmt.Sprintf("http://127.0.0.1:%d/health", port)); err == nil {
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Fatal("the lan door answered plain HTTP")
		}
	}
	// A login through the lan door is audited with route lan.
	resp, err := c.Post(base+"/api/auth/login", "application/json", strings.NewReader(`{"username":"halil","password":"s3cret"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	data, _ := os.ReadFile(filepath.Join(x.dir, "audit", "remote.jsonl"))
	if !strings.Contains(string(data), `"route":"lan"`) {
		t.Fatalf("no audit line with route lan:\n%s", data)
	}
}

// The certificate is made once per login and kept owner-only beside it, so
// the pin a device learned survives a restart.
func TestLANCertificatePersistsBesideTheLogin(t *testing.T) {
	x := startReachServer(t)
	_, fp := x.startLAN(t)
	path := LANCertPathFor(ProjectCredentials(x.dir).Path())
	if filepath.Dir(path) != filepath.Dir(ProjectCredentials(x.dir).Path()) || !strings.HasSuffix(path, "lan.pem") {
		t.Fatalf("LANCertPathFor = %s", path)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("lan certificate file mode = %v, want 0600", fi.Mode().Perm())
	}
	if err := x.s.StopLAN(); err != nil {
		t.Fatal(err)
	}
	port2 := freePort(t)
	if err := x.s.StartLAN("127.0.0.1", port2); err != nil {
		t.Fatal(err)
	}
	if got := x.s.LANFingerprint(); got != fp {
		t.Fatalf("fingerprint after reopening = %s, want %s (the pin must survive)", got, fp)
	}
}

// A policy reload that drops lan (or breaks) closes the open lan door.
func TestLANDoorClosesWhenThePolicyDropsIt(t *testing.T) {
	x := startReachServer(t)
	port, fp := x.startLAN(t)
	x.s.SetRemoteRules(RemoteRules{RequireDeviceApproval: true, MaxScope: []string{"view"}})
	if _, p := x.s.LANAddr(); p != 0 {
		t.Fatalf("lan door still open on %d after the policy dropped lan", p)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := lanGet(t, pinnedClient(fp), fmt.Sprintf("https://127.0.0.1:%d/health", port), ""); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the lan port still answers after the policy dropped lan")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

type routesReply struct {
	Session string `json:"session"`
	Routes  []struct {
		Kind        string `json:"kind"`
		URL         string `json:"url"`
		Fingerprint string `json:"fingerprint_sha256"`
	} `json:"routes"`
}

func getRoutes(t *testing.T, c *http.Client, url, token string) (int, routesReply) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var r routesReply
	_ = json.NewDecoder(resp.Body).Decode(&r)
	return resp.StatusCode, r
}

// GET /api/routes: the session's routes, each a URL and a kind; the lan
// entry carries the certificate's SHA-256. It needs a login (view).
func TestRoutesAPIListsTheLanRouteWithItsFingerprint(t *testing.T) {
	x := startReachServer(t)
	plain := &http.Client{Timeout: 5 * time.Second}
	if code, _ := getRoutes(t, plain, x.url("/api/routes"), ""); code != http.StatusUnauthorized {
		t.Fatalf("/api/routes without a login = %d, want 401", code)
	}
	r := x.approved(t, "view")
	code, got := getRoutes(t, plain, x.url("/api/routes"), r.Token)
	if code != http.StatusOK || got.Session != "reach" || len(got.Routes) != 0 {
		t.Fatalf("routes with no lan door and no relay = %d %+v, want 200, session reach, none", code, got)
	}
	port, fp := x.startLAN(t)
	code, got = getRoutes(t, plain, x.url("/api/routes"), r.Token)
	if code != http.StatusOK || len(got.Routes) != 1 {
		t.Fatalf("routes with a lan door = %d %+v", code, got)
	}
	lan := got.Routes[0]
	if lan.Kind != "lan" || lan.URL != fmt.Sprintf("https://127.0.0.1:%d", port) || lan.Fingerprint != fp {
		t.Fatalf("lan route = %+v, want https://127.0.0.1:%d with %s", lan, port, fp)
	}
	// The relay route appears while the session is shared by relay, and
	// carries no key and no fingerprint (rysh.ai's own certificate).
	x.s.SetRouteProbe("reach", make([]byte, 32))
	_, got = getRoutes(t, plain, x.url("/api/routes"), r.Token)
	if len(got.Routes) != 2 || got.Routes[1].Kind != "relay" || got.Routes[1].Fingerprint != "" {
		t.Fatalf("routes while shared by relay = %+v, want lan then relay", got.Routes)
	}
	// The list is the same over the lan door itself.
	if code, got = getRoutes(t, pinnedClient(fp), fmt.Sprintf("https://127.0.0.1:%d/api/routes", port), r.Token); code != http.StatusOK || len(got.Routes) != 2 {
		t.Fatalf("routes over the lan door = %d %+v", code, got)
	}
}

// A pairing code: random, kept only as a salted hash, 10 minutes, single
// use, at most 3 open, its scopes capped by max_scope.
func TestPairingCodeIsSingleUseHashedAndCapped(t *testing.T) {
	d, clk, path := newTestDevices(t)
	p, code, err := d.NewPairing([]string{"view", "control"}, allScopes())
	if err != nil {
		t.Fatal(err)
	}
	if len(code) < 22 || p.ID == "" {
		t.Fatalf("pairing code %q (id %q): want at least 16 random bytes", code, p.ID)
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), code) {
		t.Fatal("the registry file holds the pairing code in clear")
	}
	if _, err := d.RedeemPairing("wrong-"+code, "phone", "ua", "lan", "", allScopes()); err == nil {
		t.Fatal("a wrong pairing code was taken")
	}
	dev, err := d.RedeemPairing(code, "phone", "ua", "lan", "10.0.0.7:5000", allScopes())
	if err != nil {
		t.Fatalf("RedeemPairing: %v", err)
	}
	if !dev.Approved() || !dev.Has("control") || dev.Has("admin") {
		t.Fatalf("paired device = %+v, want approved with view+control", dev)
	}
	if _, err := d.Check(dev.ID); err != nil {
		t.Fatalf("paired device Check: %v", err)
	}
	if _, err := d.RedeemPairing(code, "again", "ua", "lan", "", allScopes()); err == nil {
		t.Fatal("a pairing code was used twice")
	}
	// Expiry.
	_, code2, err := d.NewPairing(nil, allScopes())
	if err != nil {
		t.Fatal(err)
	}
	clk.t = clk.t.Add(10*time.Minute + time.Second)
	if _, err := d.RedeemPairing(code2, "late", "ua", "lan", "", allScopes()); err == nil {
		t.Fatal("an expired pairing code was taken")
	}
	// At most 3 open.
	for i := 0; i < 3; i++ {
		if _, _, err := d.NewPairing(nil, allScopes()); err != nil {
			t.Fatalf("pairing %d: %v", i+1, err)
		}
	}
	if _, _, err := d.NewPairing(nil, allScopes()); err == nil {
		t.Fatal("a 4th open pairing code was made")
	}
	// A scope above max_scope is refused at creation.
	if _, _, err := d.NewPairing([]string{"admin"}, []string{"view", "control"}); err == nil {
		t.Fatal("a pairing above max_scope was made")
	}
}

// A policy that shrank after the link was made narrows the redeemed scopes.
func TestPairingRedeemIsCappedByTodaysMaxScope(t *testing.T) {
	d, _, _ := newTestDevices(t)
	_, code, err := d.NewPairing([]string{"view", "control", "files"}, allScopes())
	if err != nil {
		t.Fatal(err)
	}
	dev, err := d.RedeemPairing(code, "phone", "ua", "lan", "", []string{"view", "control"})
	if err != nil {
		t.Fatal(err)
	}
	if dev.Has("files") || !dev.Has("control") {
		t.Fatalf("redeemed scopes = %v, want files dropped by today's max_scope", dev.Scopes)
	}
}

// Login with a pairing code: the password is still checked; the code stands
// for the owner's approval, so the device is approved at once (R-1: the link
// was made on the host). A wrong password does not use the code up.
func TestLoginWithAPairingCodeIsApprovedAtOnce(t *testing.T) {
	x := startReachServer(t)
	_, code, err := x.s.DeviceAdmin().Pair([]string{"view", "control"})
	if err != nil {
		t.Fatal(err)
	}
	post := func(body string) (int, loginReply) {
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Post(x.url("/api/auth/login"), "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var r loginReply
		_ = json.NewDecoder(resp.Body).Decode(&r)
		return resp.StatusCode, r
	}
	if st, r := post(`{"username":"halil","password":"nope","pair_code":` + jsonQuote(code) + `}`); st != http.StatusUnauthorized || r.Token != "" {
		t.Fatalf("wrong password with a pairing code = %d %+v, want 401", st, r)
	}
	st, r := post(`{"username":"halil","password":"s3cret","device_name":"phone","pair_code":` + jsonQuote(code) + `}`)
	if st != http.StatusOK || r.Pending || r.Token == "" || r.Code != "" {
		t.Fatalf("login with a pairing code = %d %+v, want an approved device and no approval code", st, r)
	}
	if code2, _ := reachDo(t, http.MethodGet, x.url("/api/env"), r.Token, "", nil); code2 != http.StatusOK {
		t.Fatalf("paired device on /api/env = %d, want 200", code2)
	}
	if st, r := post(`{"username":"halil","password":"s3cret","pair_code":` + jsonQuote(code) + `}`); st == http.StatusOK || r.Token != "" {
		t.Fatalf("a used pairing code logged in again: %d %+v", st, r)
	}
	data, _ := os.ReadFile(filepath.Join(x.dir, "audit", "remote.jsonl"))
	if !strings.Contains(string(data), `"action":"pair"`) || !strings.Contains(string(data), `"action":"paired"`) || strings.Contains(string(data), code) {
		t.Fatalf("audit: want pair + paired lines and never the code:\n%s", data)
	}
}

// The link is the lan door's address when it is open, else the shared
// door's. The code, the fingerprint and the session ride in the fragment,
// which a browser never sends to a server; there is never a token in it.
func TestPairLinkCarriesCodeAndPinNeverAToken(t *testing.T) {
	x := startReachServer(t)
	_, code, err := x.s.DeviceAdmin().Pair(nil)
	if err != nil {
		t.Fatal(err)
	}
	link, err := x.s.PairLink(code)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "http" || u.Host != fmt.Sprintf("127.0.0.1:%d", x.shared) || strings.Contains(u.RawQuery+u.Path, code) {
		t.Fatalf("shared-door link = %s", link)
	}
	frag, _ := url.ParseQuery(u.Fragment)
	if frag.Get("pair") != code || frag.Get("s") != "reach" || frag.Get("fp") != "" {
		t.Fatalf("shared-door link fragment = %q", u.Fragment)
	}
	port, fp := x.startLAN(t)
	link, err = x.s.PairLink(code)
	if err != nil {
		t.Fatal(err)
	}
	u, _ = url.Parse(link)
	frag, _ = url.ParseQuery(u.Fragment)
	if u.Scheme != "https" || u.Host != fmt.Sprintf("127.0.0.1:%d", port) || frag.Get("fp") != fp || frag.Get("pair") != code {
		t.Fatalf("lan link = %s, want https://127.0.0.1:%d with fp %s", link, port, fp)
	}
	lower := strings.ToLower(link)
	for _, bad := range []string{"token", "jwt", "bearer", "password"} {
		if strings.Contains(lower, bad) {
			t.Fatalf("the pairing link names %q: %s", bad, link)
		}
	}
	// No door open: no link.
	_ = x.s.StopLAN()
	_ = x.s.StopShared()
	if _, err := x.s.PairLink(code); err == nil {
		t.Fatal("PairLink with no shared or lan door gave a link")
	}
}
