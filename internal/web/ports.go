// SPDX-License-Identifier: Apache-2.0

package web

// Local ports (design 120 S2). The web UI lists the TCP listeners the
// session's panes own (internal/paneports) and can forward one to another
// device. A forward is its own origin: a listener port of its own on the
// shared door's host, never a path under the rysh UI origin, so a dev app's
// scripts never share an origin with the rysh UI token in localStorage.
//
// Cookies ignore ports (B-6), so the rysh UI stays cookie-free and a forward
// is entered once through a one-time link that sets a host-only, HttpOnly,
// SameSite=Strict capability cookie named for that forward. Every forward
// strips every rysh forward cookie from the requests it passes on and from
// the cookies the app sets (B-6a), so forward A's cookie never reaches, and is
// never replaced by, forward B's app.
//
// A forward needs policy browser.port_forward (off by default) and a device
// with the ports scope: it opens only through POST /api/ports/forward, is
// bound to that device and closes on its revoke, and its one-time link goes only into that
// request's own HTTP response, never into pane output (security-lead ledger
// 1296). It serves a loopback port that is in the pane list and is not one of
// the session's own listeners. It closes when its device is revoked, the port
// leaves the pane list (the pane closed or the app stopped), the policy turns
// forwarding off, the shared door closes, or on an explicit close by the
// device that opened it, an admin device, the owner door or the pane.

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/ownports"
	"github.com/rysh-ai/rysh-cli-code/internal/paneports"
)

// forwardCookiePrefix names every forward's capability cookie.
const forwardCookiePrefix = "rysh_fwd_"

// forwardEntryPath is the one-time link's path on a forward listener.
const forwardEntryPath = "/.rysh-forward/"

// forwardTicketTTL is how long a forward's one-time link stays usable.
const forwardTicketTTL = 5 * time.Minute

// forwardCheckEvery is how often open forwards are checked against the pane
// list and the device registry.
var forwardCheckEvery = 2 * time.Second

// The reasons a forward is refused.
var (
	ErrForwardOff      = errors.New("port forwarding is off (policy browser.port_forward)")
	ErrForwardNoDevice = errors.New("a forward opens only from the web UI on a device with the ports scope (it is bound to that device and closes on its revoke)")
	ErrPortNotListed   = errors.New("that port is not a listener of this session's panes")
	ErrOwnListener     = errors.New("that port is one of rysh's own listeners")
	ErrNotLoopback     = errors.New("that listener is not on a loopback address")
	ErrNoSharedDoor    = errors.New("the web UI is not shared: start it with ##rysh web start --shared first")
	ErrForwardNotFound = errors.New("no such forward")
	ErrForwardNotYours = errors.New("only the device that opened this forward, or an admin device, may close it")
	ErrNoLanDoor       = errors.New("the lan door is not open: start it with ##rysh web lan start")
)

// Forward is one open port forward. URL, the one-time link, is set only in
// the reply that opened it.
type Forward struct {
	ID         string    `json:"id"`
	Port       int       `json:"port"`
	ListenPort int       `json:"listen_port"`
	Pane       string    `json:"pane"`
	Device     string    `json:"device,omitempty"`
	Created    time.Time `json:"created"`
	URL        string    `json:"url,omitempty"`
}

type portState struct {
	mu       sync.Mutex
	roots    func() map[string]int
	scan     func(map[string]int) ([]paneports.Listener, error)
	allowed  bool
	forwards map[string]*forward
}

type forward struct {
	Forward
	target string // the loopback host:port the forward dials
	cap    string // the cookie value

	mu         sync.Mutex
	ticket     string
	ticketExp  time.Time
	ticketUsed bool

	srv   *http.Server
	unOwn func()
}

// SetPortRoots injects the pane id -> shell pid source (the workspace's
// panes). Until it is called no pane owns a port.
func (s *Server) SetPortRoots(fn func() map[string]int) {
	s.ports.mu.Lock()
	s.ports.roots = fn
	s.ports.mu.Unlock()
}

// SetPortScanner replaces the listener scan (tests; the default runs ps and
// lsof or /proc by fixed path).
func (s *Server) SetPortScanner(fn func(map[string]int) ([]paneports.Listener, error)) {
	s.ports.mu.Lock()
	s.ports.scan = fn
	s.ports.mu.Unlock()
}

// SetPortForward installs policy browser.port_forward. Turning it off closes
// every open forward.
func (s *Server) SetPortForward(allowed bool) {
	s.ports.mu.Lock()
	s.ports.allowed = allowed
	s.ports.mu.Unlock()
	if !allowed {
		s.closeForwards(func(*forward) bool { return true }, "policy browser.port_forward is off")
	}
}

// PortForwardAllowed reports policy browser.port_forward as installed.
func (s *Server) PortForwardAllowed() bool {
	s.ports.mu.Lock()
	defer s.ports.mu.Unlock()
	return s.ports.allowed
}

// Ports lists the listeners the session's panes own.
func (s *Server) Ports() ([]paneports.Listener, error) {
	s.ports.mu.Lock()
	roots, scan := s.ports.roots, s.ports.scan
	s.ports.mu.Unlock()
	if roots == nil {
		return []paneports.Listener{}, nil
	}
	if scan == nil {
		scan = paneports.DefaultTools().Scan
	}
	l, err := scan(roots())
	if l == nil && err == nil {
		l = []paneports.Listener{}
	}
	return l, err
}

// Forwards returns the open forwards, oldest first, without their links.
func (s *Server) Forwards() []Forward {
	s.ports.mu.Lock()
	defer s.ports.mu.Unlock()
	out := make([]Forward, 0, len(s.ports.forwards))
	for _, f := range s.ports.forwards {
		out = append(out, f.Forward)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].Created.Before(out[j-1].Created); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	for i := range out {
		out[i].URL = ""
	}
	return out
}

// OpenForward forwards a pane's loopback port on a listener of its own on
// the shared door's host. device is the device that asked; a forward with no
// device is refused (ErrForwardNoDevice), as no revoke could close it. linkHost is the host name the one-time link names ("" for the
// shared door's host, or this machine's name when that is a wildcard).
func (s *Server) OpenForward(port int, device, linkHost string) (Forward, error) {
	if !s.PortForwardAllowed() {
		return Forward{}, ErrForwardOff
	}
	if device == "" {
		return Forward{}, ErrForwardNoDevice
	}
	if ownports.Has(port) {
		return Forward{}, ErrOwnListener
	}
	list, err := s.Ports()
	if err != nil {
		return Forward{}, err
	}
	var l *paneports.Listener
	for i := range list {
		if list[i].Port == port {
			l = &list[i]
			break
		}
	}
	if l == nil {
		return Forward{}, ErrPortNotListed
	}
	if !l.Loopback() {
		return Forward{}, ErrNotLoopback
	}
	host, sharedPort := s.SharedAddr()
	if sharedPort == 0 {
		return Forward{}, ErrNoSharedDoor
	}

	id, err := randomToken(4, hex.EncodeToString)
	if err != nil {
		return Forward{}, err
	}
	capability, err := randomToken(32, base64.RawURLEncoding.EncodeToString)
	if err != nil {
		return Forward{}, err
	}
	ticket, err := randomToken(24, base64.RawURLEncoding.EncodeToString)
	if err != nil {
		return Forward{}, err
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		return Forward{}, fmt.Errorf("forward listener: %w", err)
	}
	listenPort := ln.Addr().(*net.TCPAddr).Port
	target := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	if l.Addr == "::1" {
		target = net.JoinHostPort("::1", strconv.Itoa(port))
	}
	if linkHost == "" {
		linkHost = host
	}
	if ip := net.ParseIP(linkHost); linkHost == "" || (ip != nil && ip.IsUnspecified()) {
		if name, err := os.Hostname(); err == nil && name != "" {
			linkHost = name
		}
	}
	f := &forward{
		Forward: Forward{
			ID: id, Port: port, ListenPort: listenPort, Pane: l.Pane, Device: device, Created: time.Now(),
			URL: "http://" + net.JoinHostPort(linkHost, strconv.Itoa(listenPort)) + forwardEntryPath + ticket,
		},
		target: target, cap: capability, ticket: ticket, ticketExp: time.Now().Add(forwardTicketTTL),
	}
	f.srv = &http.Server{Handler: f.handler(), ReadHeaderTimeout: 10 * time.Second}
	f.unOwn = ownports.Register(listenPort)

	s.ports.mu.Lock()
	if !s.ports.allowed { // the policy turned forwarding off meanwhile
		s.ports.mu.Unlock()
		f.close()
		_ = ln.Close()
		return Forward{}, ErrForwardOff
	}
	if s.ports.forwards == nil {
		s.ports.forwards = map[string]*forward{}
	}
	s.ports.forwards[id] = f
	s.ports.mu.Unlock()

	go func() { _ = f.srv.Serve(ln) }()
	s.remoteAuditLog().Write(AuditEntry{Device: device, Action: "port_forward", Result: "ok",
		Detail: fmt.Sprintf("pane %s port %d -> :%d (%s)", l.Pane, port, listenPort, id)})
	return f.Forward, nil
}

// CloseForward closes one forward.
func (s *Server) CloseForward(id string) error {
	if n := s.closeForwards(func(f *forward) bool { return f.ID == id }, "closed"); n == 0 {
		return ErrForwardNotFound
	}
	return nil
}

// CloseForwardBy closes forward id for a web device: only the device that
// opened it, or one with the admin scope (security-lead-rysh-code 15085
// LOW-2). The pane and the owner door close any forward with CloseForward.
func (s *Server) CloseForwardBy(id string, dev Device) error {
	s.ports.mu.Lock()
	f, ok := s.ports.forwards[id]
	s.ports.mu.Unlock()
	if !ok {
		return ErrForwardNotFound
	}
	if (dev.ID == "" || f.Device != dev.ID) && !dev.Has("admin") {
		return ErrForwardNotYours
	}
	return s.CloseForward(id)
}

// closeForwards closes every forward pred picks and audits why. It returns
// how many it closed.
func (s *Server) closeForwards(pred func(*forward) bool, reason string) int {
	s.ports.mu.Lock()
	var picked []*forward
	for id, f := range s.ports.forwards {
		if pred(f) {
			picked = append(picked, f)
			delete(s.ports.forwards, id)
		}
	}
	s.ports.mu.Unlock()
	for _, f := range picked {
		f.close()
		s.remoteAuditLog().Write(AuditEntry{Device: f.Device, Action: "port_forward_close", Result: "ok",
			Detail: fmt.Sprintf("port %d :%d (%s): %s", f.Port, f.ListenPort, f.ID, reason)})
	}
	return len(picked)
}

// closeDeviceForwards closes the forwards device id opened ("" closes every
// forward: revoke --all).
func (s *Server) closeDeviceForwards(id string) {
	s.closeForwards(func(f *forward) bool { return id == "" || f.Device == id }, "device revoked")
}

func (s *Server) hasForwards() bool {
	s.ports.mu.Lock()
	defer s.ports.mu.Unlock()
	return len(s.ports.forwards) > 0
}

// watchForwards closes, each forwardCheckEvery, the forwards whose port left
// the pane list, whose device can no longer use ports, or whose shared door
// closed. A failed scan closes them all (fail closed).
func (s *Server) watchForwards(done <-chan struct{}) {
	t := time.NewTicker(forwardCheckEvery)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
		}
		if !s.hasForwards() {
			continue
		}
		if _, p := s.SharedAddr(); p == 0 {
			s.closeForwards(func(*forward) bool { return true }, "the shared door closed")
			continue
		}
		list, err := s.Ports()
		if err != nil {
			s.closeForwards(func(*forward) bool { return true }, "the port list failed: "+err.Error())
			continue
		}
		listed := map[string]bool{}
		for _, l := range list {
			listed[l.Pane+"\x00"+strconv.Itoa(l.Port)] = true
		}
		s.closeForwards(func(f *forward) bool { return !listed[f.Pane+"\x00"+strconv.Itoa(f.Port)] },
			"the port left the pane list")
		devs := s.devices()
		// A forward always has a device (OpenForward); one without would
		// fail Check and close here.
		s.closeForwards(func(f *forward) bool {
			dev, err := devs.Check(f.Device)
			return err != nil || !dev.Has("ports")
		}, "its device was revoked or lost the ports scope")
	}
}

func (f *forward) close() {
	_ = f.srv.Close()
	if f.unOwn != nil {
		f.unOwn()
	}
}

// takeTicket spends the one-time link.
func (f *forward) takeTicket(t string, now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ticketUsed || now.After(f.ticketExp) || subtle.ConstantTimeCompare([]byte(t), []byte(f.ticket)) != 1 {
		return false
	}
	f.ticketUsed = true
	return true
}

func (f *forward) handler() http.Handler {
	upstream := &url.URL{Scheme: "http", Host: f.target}
	rp := &httputil.ReverseProxy{
		// SetURL also sets Host to the upstream (dev servers check Host
		// against their own address); Rewrite drops inbound X-Forwarded-*.
		Rewrite: func(pr *httputil.ProxyRequest) { pr.SetURL(upstream) },
	}
	rp.ModifyResponse = func(resp *http.Response) error {
		dropForwardSetCookies(resp.Header)
		return nil
	}
	name := forwardCookiePrefix + f.ID
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, forwardEntryPath) {
			if !f.takeTicket(strings.TrimPrefix(r.URL.Path, forwardEntryPath), time.Now()) {
				http.Error(w, "forward: this link was used or has expired; forward the port again from rysh", http.StatusForbidden)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: name, Value: f.cap, Path: "/", HttpOnly: true,
				SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil})
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		c, err := r.Cookie(name)
		if err != nil || subtle.ConstantTimeCompare([]byte(c.Value), []byte(f.cap)) != 1 {
			http.Error(w, "forward: open the link rysh gave you", http.StatusForbidden)
			return
		}
		stripForwardCookies(r)
		rp.ServeHTTP(w, r)
	})
}

// stripForwardCookies removes every rysh forward cookie from r (B-6a).
func stripForwardCookies(r *http.Request) {
	var keep []string
	for _, c := range r.Cookies() {
		if !strings.HasPrefix(c.Name, forwardCookiePrefix) {
			keep = append(keep, c.Name+"="+c.Value)
		}
	}
	r.Header.Del("Cookie")
	if len(keep) > 0 {
		r.Header.Set("Cookie", strings.Join(keep, "; "))
	}
}

// dropForwardSetCookies removes any Set-Cookie that names a rysh forward
// cookie (B-6a): an app must not plant or overwrite one.
func dropForwardSetCookies(h http.Header) {
	vals := h.Values("Set-Cookie")
	if len(vals) == 0 {
		return
	}
	h.Del("Set-Cookie")
	for _, v := range vals {
		name, _, _ := strings.Cut(v, "=")
		if !strings.HasPrefix(strings.TrimSpace(name), forwardCookiePrefix) {
			h.Add("Set-Cookie", v)
		}
	}
}

func randomToken(n int, enc func([]byte) string) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return enc(b), nil
}

// registerPortsAPI mounts the ports API. Every route needs the ports scope
// (httpScope). The owner door passes that check, so it may list and close
// forwards, but it has no device, so OpenForward refuses it a forward.
func (s *Server) registerPortsAPI(r gin.IRouter) {
	r.GET("/api/ports", s.handlePortsList)
	r.POST("/api/ports/forward", s.handlePortsForward)
	r.POST("/api/ports/close", s.handlePortsClose)
	r.GET("/api/ports/preview-qr", s.handlePortsPreviewQR)
}

// PreviewLink is the lan route's address with the pane port to preview in its
// fragment (#ports?preview=N), for a phone on the LAN (PREVIEW a, open on
// phone). The port is checked as a forward's is, but nothing is opened, and
// the link carries no token, pairing code, ticket or cookie: the phone signs
// in as usual (security-lead 15452/15455).
func (s *Server) PreviewLink(port int) (string, error) {
	if ownports.Has(port) {
		return "", ErrOwnListener
	}
	list, err := s.Ports()
	if err != nil {
		return "", err
	}
	var l *paneports.Listener
	for i := range list {
		if list[i].Port == port {
			l = &list[i]
			break
		}
	}
	if l == nil {
		return "", ErrPortNotListed
	}
	if !l.Loopback() {
		return "", ErrNotLoopback
	}
	for _, r := range s.Routes() {
		if r.Kind == "lan" {
			return r.URL + "/#ports?preview=" + strconv.Itoa(port), nil
		}
	}
	return "", ErrNoLanDoor
}

// handlePortsPreviewQR answers GET /api/ports/preview-qr?port=N (ports scope):
// the preview link and a QR of it.
func (s *Server) handlePortsPreviewQR(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	port, err := strconv.Atoi(c.Query("port"))
	if err != nil || port <= 0 || port > 65535 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "port must be a number from 1 to 65535"})
		return
	}
	link, err := s.PreviewLink(port)
	if err != nil {
		c.JSON(forwardStatus(err), gin.H{"error": err.Error()})
		return
	}
	png, err := channels.QRPNGDataURI(link)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"url": link, "png": png})
}

type portRow struct {
	paneports.Listener
	URL         string `json:"url"`
	Forwardable bool   `json:"forwardable"`
}

func (s *Server) handlePortsList(c *gin.Context) {
	list, err := s.Ports()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	rows := make([]portRow, 0, len(list))
	for _, l := range list {
		rows = append(rows, portRow{Listener: l, URL: "http://localhost:" + strconv.Itoa(l.Port),
			Forwardable: l.Loopback() && !ownports.Has(l.Port)})
	}
	c.JSON(http.StatusOK, gin.H{"ports": rows, "forwards": s.Forwards(), "forward_allowed": s.PortForwardAllowed()})
}

func (s *Server) handlePortsForward(c *gin.Context) {
	var req struct {
		Port int `json:"port"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Port <= 0 || req.Port > 65535 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	if forwarded(c.Request) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "a forward needs a direct route to this machine (its LAN or Tailscale address), not a proxy"})
		return
	}
	device := ""
	if v, ok := c.Get(ctxDeviceKey); ok {
		if d, ok := v.(Device); ok {
			device = d.ID
		}
	}
	linkHost, _, err := net.SplitHostPort(c.Request.Host)
	if err != nil {
		linkHost = c.Request.Host
	}
	f, err := s.OpenForward(req.Port, device, linkHost)
	if err != nil {
		s.auditRequest(c.Request, device, "port_forward", "refused", err.Error())
		c.JSON(forwardStatus(err), gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"forward": f})
}

func forwardStatus(err error) int {
	switch {
	case errors.Is(err, ErrForwardOff), errors.Is(err, ErrForwardNoDevice), errors.Is(err, ErrOwnListener),
		errors.Is(err, ErrForwardNotYours):
		return http.StatusForbidden
	case errors.Is(err, ErrPortNotListed), errors.Is(err, ErrForwardNotFound), errors.Is(err, ErrNoLanDoor):
		return http.StatusNotFound
	case errors.Is(err, ErrNotLoopback):
		return http.StatusUnprocessableEntity
	case errors.Is(err, ErrNoSharedDoor):
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}

func (s *Server) handlePortsClose(c *gin.Context) {
	var req struct {
		ID string `json:"id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.ID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	var err error
	if _, owner := c.Get(ctxOwnerKey); owner {
		err = s.CloseForward(req.ID)
	} else {
		var dev Device
		if v, ok := c.Get(ctxDeviceKey); ok {
			dev, _ = v.(Device)
		}
		if err = s.CloseForwardBy(req.ID, dev); errors.Is(err, ErrForwardNotYours) {
			s.auditRequest(c.Request, dev.ID, "port_forward_close", "refused", req.ID+": "+err.Error())
		}
	}
	if err != nil {
		c.JSON(forwardStatus(err), gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"closed": req.ID})
}
