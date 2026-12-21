// SPDX-License-Identifier: Apache-2.0

// Package egress is the pane browser's egress proxy (design 120 S3, B-5): a
// small HTTP + CONNECT proxy on 127.0.0.1 that the pane's Chromium is started
// behind. Every connection is checked against the browser: policy (open,
// allowlist or off); the proxy resolves the name itself, refuses it when any
// resolved address is internal (loopback, private, ULA, link-local, metadata,
// CGNAT, unspecified, multicast, reserved), and dials the address it checked,
// so a second lookup cannot swap it (DNS rebinding). The one loopback
// exception is a port the pane itself owns (the S2 port list). Each
// connection is one line in <ryshDir>/audit/browser.jsonl (owner-only):
// time, pane, controller, host:port, allow|deny and the rule; never a URL,
// whose path and query can carry secrets.
package egress

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
)

// Mode is the browser: egress setting.
type Mode string

const (
	Open      Mode = "open"
	Allowlist Mode = "allowlist"
	Off       Mode = "off"
)

// Rules is what the proxy enforces for one connection; read again for every
// connection, so a policy reload applies to the next one.
type Rules struct {
	Mode  Mode
	Allow []string // allowlist mode: exact names, or "*.example.com" for its subdomains
	// LoopbackPorts lists the loopback ports the pane owns (design 120 S2);
	// nil = none.
	LoopbackPorts func() []int
}

// Resolver is net.Resolver's lookup; a seam for tests.
type Resolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// Config sets up one pane's proxy.
type Config struct {
	Rules      func() Rules
	Resolver   Resolver                                                          // nil = net.DefaultResolver
	Dial       func(ctx context.Context, network, addr string) (net.Conn, error) // nil = a net.Dialer
	Audit      *Audit
	Pane       string
	Controller func() string // who drives the pane now ("" = nobody); nil = unknown
}

// Proxy is one pane's running egress proxy.
type Proxy struct {
	cfg Config
	ln  net.Listener
	srv *http.Server

	mu      sync.Mutex
	tunnels map[net.Conn]struct{}
	closed  bool
}

const (
	lookupTimeout = 5 * time.Second
	dialTimeout   = 10 * time.Second
)

// Start listens on 127.0.0.1 (a free port) and serves until Close.
func Start(cfg Config) (*Proxy, error) {
	if cfg.Rules == nil {
		return nil, errors.New("egress: no rules")
	}
	if cfg.Resolver == nil {
		cfg.Resolver = net.DefaultResolver
	}
	if cfg.Dial == nil {
		d := &net.Dialer{Timeout: dialTimeout}
		cfg.Dial = d.DialContext
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &Proxy{cfg: cfg, ln: ln, tunnels: map[net.Conn]struct{}{}}
	p.srv = &http.Server{Handler: p, ReadHeaderTimeout: 10 * time.Second}
	go serve(p.srv, ln)
	return p, nil
}

// serve runs srv on ln. A seam: a test holds Serve back to prove Close does
// not depend on the Serve goroutine having run.
var serve = func(srv *http.Server, ln net.Listener) { _ = srv.Serve(ln) }

// Addr is the proxy's host:port.
func (p *Proxy) Addr() string { return p.ln.Addr().String() }

// Port is the proxy's port, for --proxy-server.
func (p *Proxy) Port() int { return p.ln.Addr().(*net.TCPAddr).Port }

// Close stops the proxy and every open tunnel.
func (p *Proxy) Close() error {
	p.mu.Lock()
	p.closed = true
	for c := range p.tunnels {
		_ = c.Close()
	}
	p.mu.Unlock()
	err := p.srv.Close()
	// http.Server.Close closes only the listeners Serve has registered. A
	// Close right after Start can run before the Serve goroutine has, and the
	// port then stays open until that goroutine runs (G10 Windows run:
	// "proxy still listening after the launch failed"). Close it here too; a
	// second close of a closed listener only returns an error.
	_ = p.ln.Close()
	return err
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var host, port string
	if r.Method == http.MethodConnect {
		h, pt, err := net.SplitHostPort(r.Host)
		if err != nil {
			http.Error(w, "bad CONNECT target", http.StatusBadRequest)
			return
		}
		host, port = h, pt
	} else {
		if !r.URL.IsAbs() || r.URL.Scheme != "http" {
			http.Error(w, "this is a proxy", http.StatusBadRequest)
			return
		}
		host, port = r.URL.Hostname(), r.URL.Port()
		if port == "" {
			port = "80"
		}
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	target := net.JoinHostPort(host, port)
	ip, rule := p.decide(r.Context(), host, port)
	if ip == nil {
		p.audit(target, "deny", rule)
		http.Error(w, "refused by the browser egress policy ("+rule+")", http.StatusForbidden)
		return
	}
	p.audit(target, "allow", rule)
	pinned := net.JoinHostPort(ip.String(), port)
	ctx, cancel := context.WithTimeout(r.Context(), dialTimeout)
	up, err := p.cfg.Dial(ctx, "tcp", pinned)
	cancel()
	if err != nil {
		http.Error(w, "upstream unreachable", http.StatusBadGateway)
		return
	}
	if r.Method == http.MethodConnect {
		p.tunnel(w, up)
		return
	}
	p.forward(w, r, up)
}

// decide returns the address to dial, or nil and the rule that refused.
func (p *Proxy) decide(ctx context.Context, host, port string) (net.IP, string) {
	rules := p.cfg.Rules()
	switch rules.Mode {
	case Open, Allowlist:
	default:
		return nil, "off" // off, or anything not understood (fail closed)
	}
	if rules.Mode == Allowlist && !allowed(host, rules.Allow) {
		return nil, "allowlist"
	}
	pn, err := strconv.Atoi(port)
	if err != nil || pn < 1 || pn > 65535 {
		return nil, "port"
	}
	var ips []net.IP
	if lit := net.ParseIP(host); lit != nil {
		ips = []net.IP{lit}
	} else {
		lctx, cancel := context.WithTimeout(ctx, lookupTimeout)
		addrs, err := p.cfg.Resolver.LookupIPAddr(lctx, host)
		cancel()
		if err != nil || len(addrs) == 0 {
			return nil, "resolve"
		}
		for _, a := range addrs {
			ips = append(ips, a.IP)
		}
	}
	rule := string(rules.Mode)
	for _, ip := range ips {
		if !internal(ip) {
			continue
		}
		// A pane port is reached as localhost or a loopback literal only: a
		// name that resolves to loopback is refused (15214 LOW-4).
		byName := host == "localhost" || net.ParseIP(host) != nil
		if ip.IsLoopback() && byName && rules.LoopbackPorts != nil && slices.Contains(rules.LoopbackPorts(), pn) {
			rule = "pane-port"
			continue
		}
		return nil, "address" // one internal address taints the name
	}
	return ips[0], rule
}

func allowed(host string, list []string) bool {
	for _, a := range list {
		a = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(a)), ".")
		if suffix, ok := strings.CutPrefix(a, "*."); ok {
			if strings.HasSuffix(host, "."+suffix) {
				return true
			}
		} else if a != "" && host == a {
			return true
		}
	}
	return false
}

var blocked = func() []*net.IPNet {
	var out []*net.IPNet
	for _, c := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15",
		"198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"::/96",                          // IPv4-compatible (deprecated); To4 does not unwrap it
		"64:ff9b::/96", "64:ff9b:1::/48", // NAT64
		"100::/64",      // discard
		"2001::/32",     // Teredo
		"2001:2::/48",   // benchmarking
		"2001:db8::/32", // documentation
		"2002::/16",     // 6to4
		"fec0::/10",     // site-local (deprecated)
	} {
		_, n, _ := net.ParseCIDR(c)
		out = append(out, n)
	}
	return out
}()

// internal reports an address the browser must not reach: loopback, private
// (RFC 1918, ULA), link-local (which holds the cloud metadata address),
// unspecified, multicast, CGNAT, NAT64, 6to4, Teredo, IPv4-compatible and the
// reserved, benchmarking and documentation ranges. An IPv4-mapped IPv6
// address is judged as its IPv4 address.
func internal(ip net.IP) bool {
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	for _, n := range blocked {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func (p *Proxy) tunnel(w http.ResponseWriter, up net.Conn) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = up.Close()
		http.Error(w, "no tunnel", http.StatusInternalServerError)
		return
	}
	down, buf, err := hj.Hijack()
	if err != nil {
		_ = up.Close()
		return
	}
	if !p.track(down, up) {
		return
	}
	defer p.untrack(down, up)
	if _, err := down.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n")); err != nil {
		return
	}
	done := make(chan struct{}, 2)
	go func() {
		// Bytes the client sent after its CONNECT line are already in buf.
		_, _ = io.Copy(up, buf)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(down, up)
		done <- struct{}{}
	}()
	<-done
}

func (p *Proxy) track(cs ...net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		for _, c := range cs {
			_ = c.Close()
		}
		return false
	}
	for _, c := range cs {
		p.tunnels[c] = struct{}{}
	}
	return true
}

func (p *Proxy) untrack(cs ...net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range cs {
		_ = c.Close()
		delete(p.tunnels, c)
	}
}

// hopHeaders are dropped on a forwarded plain-HTTP request and its answer.
var hopHeaders = []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate",
	"Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

// dropHop removes the hop-by-hop headers and every header the Connection
// header names (RFC 9110 7.6.1; 15214 LOW-3).
func dropHop(h http.Header) {
	for _, v := range h.Values("Connection") {
		for _, name := range strings.Split(v, ",") {
			if name = strings.TrimSpace(name); name != "" {
				h.Del(name)
			}
		}
	}
	for _, name := range hopHeaders {
		h.Del(name)
	}
}

// forward sends one plain-HTTP request over the already dialed, checked
// connection and copies the answer back.
func (p *Proxy) forward(w http.ResponseWriter, r *http.Request, up net.Conn) {
	used := false
	tr := &http.Transport{
		Proxy:             nil,
		DisableKeepAlives: true,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			if used {
				return nil, errors.New("egress: one connection per request")
			}
			used = true
			return up, nil
		},
	}
	defer tr.CloseIdleConnections()
	out := r.Clone(r.Context())
	out.RequestURI = ""
	dropHop(out.Header)
	resp, err := tr.RoundTrip(out)
	if err != nil {
		_ = up.Close()
		http.Error(w, "upstream failed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	dropHop(resp.Header)
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (p *Proxy) audit(target, decision, rule string) {
	ctl := ""
	if p.cfg.Controller != nil {
		ctl = p.cfg.Controller()
	}
	p.cfg.Audit.Write(Entry{Pane: p.cfg.Pane, Controller: ctl, Target: target, Decision: decision, Rule: rule})
}

// Entry is one audit line; Time is set by Write.
type Entry struct {
	Time       string `json:"time"`
	Pane       string `json:"pane"`
	Controller string `json:"controller,omitempty"`
	Target     string `json:"target"` // host:port, never a URL
	Decision   string `json:"decision"`
	Rule       string `json:"rule,omitempty"`
}

const auditMaxBytes = 10 << 20

// Audit appends browser.jsonl lines, owner-only; at 10 MB the file moves to
// browser.jsonl.1 (one old file kept).
type Audit struct {
	path string // "" writes nothing
	now  func() time.Time

	mu       sync.Mutex
	failures int
}

var shared sync.Map // ryshDir -> *Audit: one writer (one lock) per rysh dir

// NewAudit returns this process's audit writer for ryshDir ("" = none).
func NewAudit(ryshDir string) *Audit {
	if ryshDir == "" {
		return &Audit{now: time.Now}
	}
	a, _ := shared.LoadOrStore(ryshDir, &Audit{now: time.Now, path: filepath.Join(ryshDir, "audit", "browser.jsonl")})
	return a.(*Audit)
}

// Failures counts lines that could not be written.
func (a *Audit) Failures() int {
	if a == nil {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.failures
}

// Write appends e. A nil audit or one with no path writes nothing.
func (a *Audit) Write(e Entry) {
	if a == nil || a.path == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	e.Time = a.now().UTC().Format(time.RFC3339Nano)
	line, err := json.Marshal(e)
	if err == nil {
		err = a.appendLocked(append(line, '\n'))
	}
	if err != nil {
		a.failures++
	}
}

func (a *Audit) appendLocked(line []byte) error {
	if err := privfile.MkdirAllOwnerOnly(filepath.Dir(a.path)); err != nil {
		return err
	}
	if fi, err := os.Lstat(a.path); err == nil && fi.Size()+int64(len(line)) > auditMaxBytes {
		if err := os.Rename(a.path, a.path+".1"); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(a.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	if err := privfile.Check(a.path); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
