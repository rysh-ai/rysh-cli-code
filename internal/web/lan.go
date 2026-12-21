// SPDX-License-Identifier: Apache-2.0

package web

// The LAN door (design 119 S2, amendment r5: no Tailscale route).
//
// A third listener onto the same routes as the shared door, for a phone or a
// laptop on the same network: the same login, the same device registry, the
// same Host and Origin checks, but TLS with a certificate this session made
// itself. Clients pin that certificate's SHA-256 (R-5): they learn it only
// from a pairing link or QR made on the host (##rysh web pair) or from the
// route list fetched over the relay's rysh.ai TLS, never on first use.
//
// The door is off by default. It opens only while the policy says lan in
// every file that has a remote: section AND lists lan among remote.routes
// (policy.RemoteRules.LANAllowed); a policy reload that drops it, or a broken
// policy, closes it (SetRemoteRules). It binds one address on this network:
// private, link-local or loopback, never every interface.
//
// The certificate and its key are made once per login and kept owner-only
// (privfile) beside the login file (<x>auth.json gives <x>lan.pem), so the
// pin a device learned survives a restart and a sibling daemon serving the
// same login serves the same certificate. The key is never logged.

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/rysh-ai/rysh-cli-code/internal/ownports"
	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
)

// lanCertValidity is how long a made certificate lasts; a day before its end
// a new one is made (and devices pair again for the new pin).
const lanCertValidity = 825 * 24 * time.Hour

// lanDoor is the open lan door. Guarded by Server.mu.
type lanDoor struct {
	srv   *http.Server
	ln    net.Listener
	host  string
	port  int
	fp    string // hex SHA-256 of the certificate's DER
	unOwn func()
}

// lanCtxKey marks a request as having arrived through the lan door (it is
// also marked shared: the login is always required).
type lanCtxKey struct{}

func arrivedLAN(r *http.Request) bool {
	v, _ := r.Context().Value(lanCtxKey{}).(bool)
	return v
}

// PairDirFor is the owner-only directory beside a login file where an
// above-view pairing's link and QR are written: "<x>auth.json" gives "<x>pair".
func PairDirFor(credsPath string) string {
	if credsPath == "" {
		return ""
	}
	dir, base := filepath.Split(credsPath)
	return filepath.Join(dir, strings.TrimSuffix(base, "auth.json")+"pair")
}

// PairDir is PairDirFor this server's login; "" when it has none on disk.
func (s *Server) PairDir() string {
	s.credsMu.RLock()
	ref := s.credsRef
	s.credsMu.RUnlock()
	if ref.RyshDir == "" {
		return ""
	}
	return PairDirFor(ref.Path())
}

// LANCertPathFor is the lan certificate beside a login file: "<x>auth.json"
// gives "<x>lan.pem".
func LANCertPathFor(credsPath string) string {
	if credsPath == "" {
		return ""
	}
	dir, base := filepath.Split(credsPath)
	return filepath.Join(dir, strings.TrimSuffix(base, "auth.json")+"lan.pem")
}

// lanBindOK refuses a bind that is not on this network.
func lanBindOK(host string) error {
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return fmt.Errorf("the lan door binds an IP address on this LAN, not %q", host)
	}
	if ip.IsUnspecified() {
		return fmt.Errorf("the lan door binds one LAN address, not %s (every interface could include a public one)", host)
	}
	if !(ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast()) {
		return fmt.Errorf("%s is not a LAN address (private, link-local or loopback) — the lan door never binds a public one", host)
	}
	return nil
}

// StartLAN opens the lan door on host:port with the session's certificate.
// The server must be running with a login, and the policy must allow lan.
// Opening a second lan door closes the first.
func (s *Server) StartLAN(host string, port int) error {
	s.mu.Lock()
	engine, running := s.engine, s.running
	s.mu.Unlock()
	if !running || engine == nil {
		return fmt.Errorf("web server is not running")
	}
	if !s.RemoteRules().LAN {
		return errors.New("the lan door is off: the policy needs remote.lan: true (in the org file too, if it has a remote: section) and lan among remote.routes")
	}
	if s.credentials() == nil {
		return fmt.Errorf("no web login configured — the lan door is never served without one")
	}
	if port <= 0 || port > 65535 {
		return fmt.Errorf("port %d out of range (1-65535)", port)
	}
	if err := lanBindOK(host); err != nil {
		return err
	}
	cert, fp, err := loadOrCreateLANCert(s.lanCertPath(), time.Now())
	if err != nil {
		return err
	}
	gated := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), gatedCtxKey{}, true)
		engine.ServeHTTP(w, r.WithContext(context.WithValue(ctx, lanCtxKey{}, true)))
	})
	addr := net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(port))
	raw, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}
	_ = s.StopLAN()
	// TLS 1.3 only (design 147 LAN-DOOR, 16153): a client's pin match is then
	// always the CertificateVerify signature over its own fresh random.
	ln := tls.NewListener(raw, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13})
	srv := &http.Server{Handler: gated, ReadHeaderTimeout: 10 * time.Second}
	d := &lanDoor{srv: srv, ln: ln, host: strings.Trim(host, "[]"), port: port, fp: fp}
	if tcp, ok := raw.Addr().(*net.TCPAddr); ok {
		d.unOwn = ownports.Register(tcp.Port)
	}
	s.mu.Lock()
	s.lan = d
	s.mu.Unlock()
	s.remoteAuditLog().Write(AuditEntry{Route: "lan", Action: "route_open", Result: "ok", Detail: addr})
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			s.logger.Error("lan web listener error", "err", err)
		}
	}()
	return nil
}

// StopLAN closes the lan door; a no-op when none is open.
func (s *Server) StopLAN() error {
	s.mu.Lock()
	srv := s.closeLANLocked()
	s.mu.Unlock()
	if srv == nil {
		return nil
	}
	return srv.Close()
}

// closeLANLocked forgets the lan door and returns its server for the caller
// to close. Callers hold s.mu.
func (s *Server) closeLANLocked() *http.Server {
	d := s.lan
	if d == nil {
		return nil
	}
	s.lan = nil
	releaseOwn(&d.unOwn)
	return d.srv
}

// LANAddr is the lan door's host and port, or ("", 0) when closed.
func (s *Server) LANAddr() (string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lan == nil {
		return "", 0
	}
	return s.lan.host, s.lan.port
}

// LANFingerprint is the lan certificate's SHA-256 (hex), "" when closed.
func (s *Server) LANFingerprint() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lan == nil {
		return ""
	}
	return s.lan.fp
}

// lanCertPath is the certificate file beside the login in force; "" keeps
// it in memory (a server that follows no login file: tests).
func (s *Server) lanCertPath() string {
	s.credsMu.RLock()
	ref := s.credsRef
	s.credsMu.RUnlock()
	if ref.RyshDir == "" {
		return ""
	}
	return LANCertPathFor(ref.Path())
}

// loadOrCreateLANCert returns the certificate at path and its fingerprint,
// making a new one when there is none or it ends within a day. A file that is
// not owner-only is refused, never used or replaced.
func loadOrCreateLANCert(path string, now time.Time) (tls.Certificate, string, error) {
	if path != "" {
		cert, fp, err := readLANCert(path, now)
		if err == nil {
			return cert, fp, nil
		}
		if !errors.Is(err, errLANCertRenew) {
			return tls.Certificate{}, "", err
		}
	}
	data, err := newLANCertPEM(now)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	if path == "" {
		return parseLANCert(data, now)
	}
	if err := privfile.MkdirAllOwnerOnly(filepath.Dir(path)); err != nil {
		return tls.Certificate{}, "", fmt.Errorf("lan certificate: %w", err)
	}
	if err := privfile.WriteFile(path, data); err != nil {
		return tls.Certificate{}, "", fmt.Errorf("lan certificate: %w", err)
	}
	// Read back what is on disk: a sibling daemon that wrote at the same time
	// wins, and both then serve the one certificate.
	return readLANCert(path, now)
}

// errLANCertRenew: no usable certificate on disk; make one.
var errLANCertRenew = errors.New("lan certificate: none or expiring")

func readLANCert(path string, now time.Time) (tls.Certificate, string, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return tls.Certificate{}, "", errLANCertRenew
	}
	if err := privfile.Check(path); err != nil {
		return tls.Certificate{}, "", fmt.Errorf("lan certificate %s: %w", path, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("lan certificate: %w", err)
	}
	cert, fp, err := parseLANCert(data, now)
	if err != nil {
		return tls.Certificate{}, "", errLANCertRenew
	}
	return cert, fp, nil
}

func parseLANCert(data []byte, now time.Time) (tls.Certificate, string, error) {
	cert, err := tls.X509KeyPair(data, data)
	if err != nil || len(cert.Certificate) == 0 {
		return tls.Certificate{}, "", errLANCertRenew
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil || !now.Before(leaf.NotAfter.Add(-24*time.Hour)) {
		return tls.Certificate{}, "", errLANCertRenew
	}
	cert.Leaf = leaf
	return cert, certFingerprint(cert.Certificate[0]), nil
}

// newLANCertPEM makes a self-signed ECDSA P-256 server certificate and its
// key, PEM-encoded in one file. Clients check the pin, not the names.
func newLANCertPEM(now time.Time) ([]byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("lan certificate key: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, fmt.Errorf("lan certificate serial: %w", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "rysh lan door"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(lanCertValidity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("lan certificate: %w", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("lan certificate key: %w", err)
	}
	out := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return append(out, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})...), nil
}

// certFingerprint is the hex SHA-256 of a certificate's DER, the pin.
func certFingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

// DefaultLANPort is the lan door's port when none is given.
const DefaultLANPort = 7443

// DefaultLANHost is this machine's first private IPv4 address ("" when it
// has none), the lan door's bind when none is given.
func DefaultLANHost() string {
	if hs := advertiseHosts("0.0.0.0"); len(hs) > 0 {
		return hs[0]
	}
	return ""
}

// lanInterfaceAddrs lists this machine's addresses; a seam for tests.
var lanInterfaceAddrs = net.InterfaceAddrs

// advertiseHosts are the addresses a client on the network can use for a
// door bound to host: host itself, or for an unspecified bind every private
// or link-local IPv4 address of this machine.
func advertiseHosts(host string) []string {
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsUnspecified() {
		return []string{host}
	}
	addrs, err := lanInterfaceAddrs()
	if err != nil {
		return nil
	}
	var out []string
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok || n.IP.To4() == nil || n.IP.IsLoopback() {
			continue
		}
		if n.IP.IsPrivate() || n.IP.IsLinkLocalUnicast() {
			out = append(out, n.IP.String())
		}
	}
	return out
}

// Route is one way to reach this session (design 119 "Routes").
type Route struct {
	Kind string `json:"kind"`
	URL  string `json:"url,omitempty"`
	// FingerprintSHA256 is the lan certificate's pin (hex); lan only.
	FingerprintSHA256 string `json:"fingerprint_sha256,omitempty"`
}

// Routes is the session's route list, best first: each lan address, then the
// relay while the session is shared by relay (it carries no URL or key: the
// client reaches it through rysh.ai, whose certificate it checks).
func (s *Server) Routes() []Route {
	out := []Route{}
	s.mu.Lock()
	d := s.lan
	var host, fp string
	var port int
	if d != nil {
		host, port, fp = d.host, d.port, d.fp
	}
	s.mu.Unlock()
	if d != nil {
		for _, h := range advertiseHosts(host) {
			out = append(out, Route{Kind: "lan", URL: "https://" + net.JoinHostPort(h, strconv.Itoa(port)), FingerprintSHA256: fp})
		}
	}
	if s.RouteProbeArmed() {
		out = append(out, Route{Kind: "relay"})
	}
	return out
}

func (s *Server) registerRoutesAPI(r gin.IRoutes) {
	r.GET("/api/routes", s.handleRoutes)
}

// handleRoutes answers GET /api/routes (view scope, authMiddleware).
func (s *Server) handleRoutes(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"session": s.sessionName, "routes": s.Routes()})
}

// PairLink is the host-made pairing link for code: the lan door's address
// when it is open, else the shared door's. The code, the session and the lan
// pin ride in the fragment, which a browser never sends to a server or puts
// in a log; the link never carries a token or the password.
func (s *Server) PairLink(code string) (string, error) {
	q := url.Values{}
	q.Set("pair", code)
	q.Set("s", s.sessionName)
	for _, r := range s.Routes() {
		if r.Kind == "lan" {
			q.Set("fp", r.FingerprintSHA256)
			return r.URL + "/#" + q.Encode(), nil
		}
	}
	if host, port := s.SharedAddr(); port > 0 {
		if hs := advertiseHosts(host); len(hs) > 0 {
			return "http://" + net.JoinHostPort(hs[0], strconv.Itoa(port)) + "/#" + q.Encode(), nil
		}
	}
	return "", errors.New("no door to pair through: open the lan door (##rysh web lan start) or a shared address (##rysh web start --bind <addr> --port <n>)")
}
