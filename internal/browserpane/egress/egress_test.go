// SPDX-License-Identifier: Apache-2.0

package egress

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// Design 120 S3 (B-5): the pane browser's egress proxy resolves each host
// itself, checks every resolved IP (no loopback, private, ULA, link-local or
// metadata address; loopback only for the pane's own S2 ports), dials the
// checked IP (pinned: no second lookup), refuses with 403 under the browser:
// policy, and writes one audit line per connection with host:port, never a URL.

// fakeResolver answers from a table; seq makes a name answer differently on
// each lookup (a rebinding resolver).
type fakeResolver struct {
	mu    sync.Mutex
	table map[string][]string
	seq   map[string][][]string
	calls map[string]int
}

func (r *fakeResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.calls == nil {
		r.calls = map[string]int{}
	}
	n := r.calls[host]
	r.calls[host]++
	ips := r.table[host]
	if s, ok := r.seq[host]; ok {
		ips = s[min(n, len(s)-1)]
	}
	if len(ips) == 0 {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	var out []net.IPAddr
	for _, ip := range ips {
		out = append(out, net.IPAddr{IP: net.ParseIP(ip)})
	}
	return out, nil
}

func (r *fakeResolver) count(host string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls[host]
}

// fakeDial records each address it is asked for and answers with an in-memory
// upstream: "200 ok" to a plain GET, an echo of the first line on a tunnel.
type fakeDial struct {
	mu      sync.Mutex
	addrs   []string
	headers []string // header lines of the plain requests it got
}

func (d *fakeDial) dial(_ context.Context, _, addr string) (net.Conn, error) {
	d.mu.Lock()
	d.addrs = append(d.addrs, addr)
	d.mu.Unlock()
	c, s := net.Pipe()
	go func() {
		defer s.Close()
		br := bufio.NewReader(s)
		line, err := br.ReadString('\n')
		if err != nil {
			return
		}
		if strings.HasPrefix(line, "GET ") {
			for {
				l, err := br.ReadString('\n')
				if err != nil || l == "\r\n" {
					break
				}
				d.mu.Lock()
				d.headers = append(d.headers, strings.TrimSpace(l))
				d.mu.Unlock()
			}
			_, _ = s.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"))
			return
		}
		_, _ = s.Write([]byte("echo:" + line))
	}()
	return c, nil
}

func (d *fakeDial) dialed() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.addrs...)
}

type rig struct {
	p     *Proxy
	res   *fakeResolver
	dial  *fakeDial
	audit string
}

func newRig(t *testing.T, rules Rules, res *fakeResolver) *rig {
	t.Helper()
	dir := t.TempDir()
	d := &fakeDial{}
	p, err := Start(Config{
		Rules:      func() Rules { return rules },
		Resolver:   res,
		Dial:       d.dial,
		Audit:      NewAudit(dir),
		Pane:       "p1",
		Controller: func() string { return "agent" },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return &rig{p: p, res: res, dial: d, audit: filepath.Join(dir, "audit", "browser.jsonl")}
}

// connect sends CONNECT target through the proxy and returns the status line.
func (r *rig) connect(t *testing.T, target string) string {
	t.Helper()
	c, err := net.DialTimeout("tcp", r.p.Addr(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		t.Fatalf("CONNECT %s: %v", target, err)
	}
	return strings.TrimSpace(line)
}

func (r *rig) lines(t *testing.T) []Entry {
	t.Helper()
	b, err := os.ReadFile(r.audit)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []Entry
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l == "" {
			continue
		}
		var e Entry
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatalf("audit line %q: %v", l, err)
		}
		out = append(out, e)
	}
	return out
}

func TestEgressDeniesEveryInternalAddress(t *testing.T) {
	res := &fakeResolver{table: map[string][]string{
		"loop.test":  {"127.0.0.1"},
		"ten.test":   {"10.0.0.5"},
		"rfc.test":   {"192.168.1.1"},
		"meta.test":  {"169.254.169.254"},
		"ula.test":   {"fd00::1"},
		"v6lo.test":  {"::1"},
		"cgnat.test": {"100.64.0.1"},
		"mixed.test": {"93.184.216.34", "10.1.1.1"}, // one internal address taints the name
		"zero.test":  {"0.0.0.0"},
		"map.test":   {"::ffff:10.0.0.1"}, // an IPv4-mapped internal address
	}}
	r := newRig(t, Rules{Mode: Open}, res)
	for host := range res.table {
		if got := r.connect(t, host+":443"); !strings.Contains(got, " 403 ") {
			t.Errorf("CONNECT %s:443 = %q, want 403 (internal address)", host, got)
		}
	}
	if d := r.dial.dialed(); len(d) != 0 {
		t.Errorf("dialed %v, want nothing dialed for an internal address", d)
	}
	lines := r.lines(t)
	if len(lines) != len(res.table) {
		t.Fatalf("audit has %d lines, want %d (one per connection)", len(lines), len(res.table))
	}
	for _, e := range lines {
		if e.Decision != "deny" || e.Rule != "address" || e.Pane != "p1" || e.Controller != "agent" {
			t.Errorf("audit line %+v, want deny by rule address for pane p1, controller agent", e)
		}
	}
}

func TestEgressDialsTheCheckedIPOnly(t *testing.T) {
	// The name answers a public address first, then loopback: the proxy must
	// look it up once and dial the address it checked.
	res := &fakeResolver{seq: map[string][][]string{"rebind.test": {{"93.184.216.34"}, {"127.0.0.1"}}}}
	r := newRig(t, Rules{Mode: Open}, res)
	if got := r.connect(t, "rebind.test:443"); !strings.Contains(got, " 200 ") {
		t.Fatalf("CONNECT = %q, want 200 for a public address", got)
	}
	if d := r.dial.dialed(); len(d) != 1 || d[0] != "93.184.216.34:443" {
		t.Errorf("dialed %v, want only the checked 93.184.216.34:443", d)
	}
	if n := res.count("rebind.test"); n != 1 {
		t.Errorf("looked rebind.test up %d times, want 1 (no second lookup)", n)
	}
	if l := r.lines(t); len(l) != 1 || l[0].Decision != "allow" || l[0].Target != "rebind.test:443" {
		t.Errorf("audit = %+v, want one allow line for rebind.test:443", l)
	}
}

func TestEgressAllowlist(t *testing.T) {
	res := &fakeResolver{table: map[string][]string{
		"api.github.com": {"140.82.112.6"}, "github.com": {"140.82.112.4"},
		"docs.example.com": {"93.184.216.34"}, "evil.example": {"203.0.113.9"},
	}}
	r := newRig(t, Rules{Mode: Allowlist, Allow: []string{"*.github.com", "docs.example.com"}}, res)
	for host, want := range map[string]string{
		"api.github.com": " 200 ", "docs.example.com": " 200 ", "evil.example": " 403 ",
		"github.com": " 403 ", // *.github.com is the subdomains only
	} {
		if got := r.connect(t, host+":443"); !strings.Contains(got, want) {
			t.Errorf("CONNECT %s = %q, want %q", host, got, want)
		}
	}
	if n := res.count("evil.example"); n != 0 {
		t.Errorf("looked up a name the allowlist refuses %d times, want 0 (refused before any lookup)", n)
	}
	var denied []string
	for _, e := range r.lines(t) {
		if e.Decision == "deny" {
			if e.Rule != "allowlist" {
				t.Errorf("deny line %+v, want rule allowlist", e)
			}
			denied = append(denied, e.Target)
		}
	}
	if len(denied) != 2 {
		t.Errorf("deny lines for %v, want evil.example:443 and github.com:443", denied)
	}
}

func TestEgressOffRefusesEverything(t *testing.T) {
	res := &fakeResolver{table: map[string][]string{"docs.example.com": {"93.184.216.34"}}}
	r := newRig(t, Rules{Mode: Off}, res)
	if got := r.connect(t, "docs.example.com:443"); !strings.Contains(got, " 403 ") {
		t.Errorf("CONNECT with egress off = %q, want 403", got)
	}
	if l := r.lines(t); len(l) != 1 || l[0].Rule != "off" {
		t.Errorf("audit = %+v, want one deny line by rule off", l)
	}
	// An unknown mode is off (fail closed).
	r2 := newRig(t, Rules{Mode: "sideways"}, res)
	if got := r2.connect(t, "docs.example.com:443"); !strings.Contains(got, " 403 ") {
		t.Errorf("CONNECT with an unknown mode = %q, want 403", got)
	}
	if d := append(r.dial.dialed(), r2.dial.dialed()...); len(d) != 0 {
		t.Errorf("dialed %v with egress off", d)
	}
}

func TestEgressLoopbackOnlyForThePanesOwnPorts(t *testing.T) {
	res := &fakeResolver{table: map[string][]string{"localhost": {"127.0.0.1"}}}
	r := newRig(t, Rules{Mode: Allowlist, Allow: []string{"localhost"}, LoopbackPorts: func() []int { return []int{5173} }}, res)
	if got := r.connect(t, "localhost:5173"); !strings.Contains(got, " 200 ") {
		t.Errorf("CONNECT localhost:5173 (a pane-owned port) = %q, want 200", got)
	}
	if got := r.connect(t, "localhost:8080"); !strings.Contains(got, " 403 ") {
		t.Errorf("CONNECT localhost:8080 (not pane-owned) = %q, want 403", got)
	}
	if got := r.connect(t, "127.0.0.1:5173"); !strings.Contains(got, " 403 ") {
		t.Errorf("CONNECT 127.0.0.1:5173 = %q, want 403 (an IP literal is not on the allowlist)", got)
	}
	if d := r.dial.dialed(); len(d) != 1 || d[0] != "127.0.0.1:5173" {
		t.Errorf("dialed %v, want only 127.0.0.1:5173", d)
	}
}

func TestEgressPlainHTTPIsCheckedAndLogsNoURL(t *testing.T) {
	res := &fakeResolver{table: map[string][]string{"docs.example.com": {"93.184.216.34"}, "evil.example": {"203.0.113.9"}}}
	r := newRig(t, Rules{Mode: Allowlist, Allow: []string{"docs.example.com"}}, res)
	pu, _ := url.Parse("http://" + r.p.Addr())
	proxied := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(pu)}}
	resp, err := proxied.Get("http://docs.example.com/guide?q=abc123")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("GET via the proxy = %d, want 200", resp.StatusCode)
	}
	resp, err = proxied.Get("http://evil.example/x?q=abc123")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("GET evil.example via the proxy = %d, want 403", resp.StatusCode)
	}
	if d := r.dial.dialed(); len(d) != 1 || d[0] != "93.184.216.34:80" {
		t.Errorf("dialed %v, want only 93.184.216.34:80", d)
	}
	raw, _ := os.ReadFile(r.audit)
	if strings.Contains(string(raw), "abc123") || strings.Contains(string(raw), "/guide") {
		t.Errorf("audit holds a path or query: %s", raw)
	}
	if !strings.Contains(string(raw), `"docs.example.com:80"`) || !strings.Contains(string(raw), `"evil.example:80"`) {
		t.Errorf("audit lacks the host:port targets: %s", raw)
	}
}

func TestEgressAuditFileIsOwnerOnly(t *testing.T) {
	res := &fakeResolver{table: map[string][]string{"docs.example.com": {"93.184.216.34"}}}
	r := newRig(t, Rules{Mode: Open}, res)
	r.connect(t, "docs.example.com:443")
	fi, err := os.Stat(r.audit)
	if err != nil {
		t.Fatal(err)
	}
	if m := fi.Mode().Perm(); wintest.PermDiffers(t, fi.Mode(), 0o600) {
		t.Errorf("browser.jsonl mode %o, want 600", m)
	}
}

// G10 (Windows): a Close right after Start, before the Serve goroutine has
// run, still stops the listener. http.Server.Close alone closes only the
// listeners Serve registered, so the port stayed open after a failed launch.
func TestEgressCloseBeforeServeStopsListening(t *testing.T) {
	hold := make(chan struct{})
	orig := serve
	serve = func(srv *http.Server, ln net.Listener) { <-hold; orig(srv, ln) }
	t.Cleanup(func() { serve = orig })
	p, err := Start(Config{Rules: func() Rules { return Rules{Mode: Off} }})
	if err != nil {
		close(hold)
		t.Fatal(err)
	}
	addr := p.Addr()
	_ = p.Close()
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	close(hold)
	if err == nil {
		c.Close()
		t.Fatalf("proxy still listening on %s after Close (Serve had not started)", addr)
	}
}

func TestEgressListensOnLoopbackOnly(t *testing.T) {
	r := newRig(t, Rules{Mode: Off}, &fakeResolver{})
	if a := r.p.Addr(); !strings.HasPrefix(a, "127.0.0.1:") {
		t.Errorf("proxy listens on %s, want 127.0.0.1 only", a)
	}
}

// raw sends one request line plus headers to the proxy and returns the status line.
func (r *rig) raw(t *testing.T, req string) string {
	t.Helper()
	c, err := net.DialTimeout("tcp", r.p.Addr(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		t.Fatalf("raw request: %v", err)
	}
	return strings.TrimSpace(line)
}

// security-lead 15214 LOW-1: the special-purpose ranges a public resolver can
// still answer with are internal too.
func TestEgressDeniesTheSpecialPurposeRanges(t *testing.T) {
	res := &fakeResolver{table: map[string][]string{
		"doc3.test":    {"203.0.113.9"},
		"compat.test":  {"::10.0.0.1"}, // IPv4-compatible: To4 does not unwrap it
		"sixto4.test":  {"2002:a00:1::1"},
		"teredo.test":  {"2001::1"},
		"discard.test": {"100::1"},
		"bench6.test":  {"2001:2::1"},
	}}
	r := newRig(t, Rules{Mode: Open}, res)
	for host := range res.table {
		if got := r.connect(t, host+":443"); !strings.Contains(got, " 403 ") {
			t.Errorf("CONNECT %s:443 = %q, want 403", host, got)
		}
	}
	if d := r.dial.dialed(); len(d) != 0 {
		t.Errorf("dialed %v", d)
	}
}

// LOW-2 + LOW-3: a forwarded plain request carries no Proxy-Authorization and
// none of the headers its Connection header names; an https URL in absolute
// form is refused (https goes by CONNECT).
func TestEgressForwardDropsHopHeaders(t *testing.T) {
	res := &fakeResolver{table: map[string][]string{"docs.example.com": {"93.184.216.34"}}}
	r := newRig(t, Rules{Mode: Open}, res)
	got := r.raw(t, "GET http://docs.example.com/ HTTP/1.1\r\nHost: docs.example.com\r\n"+
		"Proxy-Authorization: test-only\r\nConnection: X-Hop-One, close\r\nX-Hop-One: 1\r\nX-Kept: 1\r\n\r\n")
	if !strings.Contains(got, " 200 ") {
		t.Fatalf("GET = %q, want 200", got)
	}
	r.dial.mu.Lock()
	h := strings.ToLower(strings.Join(r.dial.headers, "\n"))
	r.dial.mu.Unlock()
	for _, bad := range []string{"proxy-authorization", "x-hop-one"} {
		if strings.Contains(h, bad) {
			t.Errorf("upstream got %s:\n%s", bad, h)
		}
	}
	if !strings.Contains(h, "x-kept") {
		t.Errorf("upstream lost an end-to-end header:\n%s", h)
	}
	if got := r.raw(t, "GET https://docs.example.com/ HTTP/1.1\r\nHost: docs.example.com\r\n\r\n"); !strings.Contains(got, " 400 ") {
		t.Errorf("https in absolute form = %q, want 400", got)
	}
}

// LOW-2: in allowlist mode an IP literal passes only when the list names it.
func TestEgressAllowlistIPLiteralNeedsAnEntry(t *testing.T) {
	r := newRig(t, Rules{Mode: Allowlist, Allow: []string{"93.184.216.34"}}, &fakeResolver{})
	if got := r.connect(t, "93.184.216.34:443"); !strings.Contains(got, " 200 ") {
		t.Errorf("CONNECT a listed literal = %q, want 200", got)
	}
	if got := r.connect(t, "93.184.216.35:443"); !strings.Contains(got, " 403 ") {
		t.Errorf("CONNECT an unlisted literal = %q, want 403", got)
	}
}

// LOW-4: the pane-port exception is for localhost or a loopback literal only;
// a name that resolves to loopback stays refused, pane port or not.
func TestEgressPanePortOnlyByLoopbackName(t *testing.T) {
	res := &fakeResolver{table: map[string][]string{"localhost": {"127.0.0.1"}, "lo.rebind.test": {"127.0.0.1"}}}
	r := newRig(t, Rules{Mode: Open, LoopbackPorts: func() []int { return []int{5173} }}, res)
	for target, want := range map[string]string{
		"localhost:5173": " 200 ", "127.0.0.1:5173": " 200 ", "[::1]:5173": " 200 ",
		"lo.rebind.test:5173": " 403 ",
	} {
		if got := r.connect(t, target); !strings.Contains(got, want) {
			t.Errorf("CONNECT %s = %q, want %q", target, got, want)
		}
	}
}

// LOW-2: at 10 MB the audit moves to browser.jsonl.1 and a fresh owner-only
// file starts.
func TestEgressAuditRotates(t *testing.T) {
	res := &fakeResolver{table: map[string][]string{"docs.example.com": {"93.184.216.34"}}}
	r := newRig(t, Rules{Mode: Open}, res)
	if err := os.MkdirAll(filepath.Dir(r.audit), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.audit, make([]byte, 10<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	r.connect(t, "docs.example.com:443")
	old, err := os.Stat(r.audit + ".1")
	if err != nil || old.Size() != 10<<20 {
		t.Fatalf("browser.jsonl.1 = %v, %v; want the full old file", old, err)
	}
	fi, err := os.Stat(r.audit)
	if err != nil || fi.Size() == 0 || fi.Size() > 4096 || wintest.PermDiffers(t, fi.Mode(), 0o600) {
		t.Fatalf("new browser.jsonl = %v, %v; want one fresh owner-only line", fi, err)
	}
}

// E-108: a Close straight after Start leaves the port refusing. Close used to
// stop only the http.Server, which closes only the listeners Serve has
// registered; when Close won the race with the Serve goroutine, the listener
// stayed open (accepting) until that goroutine ran.
func TestEgressCloseRightAfterStartClosesThePort(t *testing.T) {
	// One P: the Serve goroutine Start spawns cannot run before this one
	// blocks, so Close reliably wins the race the old code lost.
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	for i := 0; i < 200; i++ {
		p, err := Start(Config{Rules: func() Rules { return Rules{Mode: Off} }, Audit: NewAudit(t.TempDir())})
		if err != nil {
			t.Fatal(err)
		}
		addr := p.Addr()
		_ = p.Close()
		if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
			_ = c.Close()
			t.Fatalf("start/close %d: %s still accepts after Close", i, addr)
		}
	}
}
