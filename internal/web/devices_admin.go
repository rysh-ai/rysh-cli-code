// SPDX-License-Identifier: Apache-2.0

package web

// Design 119 S1 on the server: which device a request is, what it may do,
// and the owner's device commands (approve, revoke, revoke --all) shared by
// the TUI (`##rysh web devices`, internal/actors) and the web Devices API.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// RemoteRules is the part of the policy's remote: section the web doors
// enforce in S1 (policy.RemoteRules, set by the WorkspaceActor).
type RemoteRules struct {
	RequireDeviceApproval bool
	MaxScope              []string
	// LAN is the policy's yes for the lan door (design 119 S2):
	// remote.lan in every file AND lan among remote.routes.
	LAN bool
}

// allRemoteScopes is every scope a device can hold, the default max_scope.
var allRemoteScopes = []string{"view", "control", "files", "browser", "ports", "admin"}

func defaultRemoteRules() RemoteRules {
	return RemoteRules{RequireDeviceApproval: true, MaxScope: allRemoteScopes}
}

// deviceConnCheckEvery is how often open sockets are checked against the
// registry and the login file (revoke from another daemon, idle, key change).
const deviceConnCheckEvery = 500 * time.Millisecond

type reachState struct {
	mu       sync.Mutex
	rules    *RemoteRules
	devs     *Devices
	audit    *remoteAudit
	auditDir string
	conns    map[*wsClient]struct{}
}

// Gin context keys set by authMiddleware.
const (
	ctxDeviceKey = "rysh.device"
	ctxOwnerKey  = "rysh.owner"
)

// SetRemoteRules installs the policy's remote rules. Until it is called the
// defaults hold: approval required, every scope allowed, no lan door. Rules
// without lan close an open lan door (a reload that drops it, or a broken
// policy).
func (s *Server) SetRemoteRules(r RemoteRules) {
	r.MaxScope = append([]string(nil), r.MaxScope...)
	s.reach.mu.Lock()
	s.reach.rules = &r
	s.reach.mu.Unlock()
	if !r.LAN {
		if _, port := s.LANAddr(); port > 0 {
			_ = s.StopLAN()
			s.remoteAuditLog().Write(AuditEntry{Route: "lan", Action: "route_closed", Result: "ok", Detail: "the policy no longer allows lan"})
		}
	}
}

// RemoteRules is the remote rules in force (the defaults until
// SetRemoteRules).
func (s *Server) RemoteRules() RemoteRules {
	s.reach.mu.Lock()
	defer s.reach.mu.Unlock()
	if s.reach.rules == nil {
		return defaultRemoteRules()
	}
	return *s.reach.rules
}

// devices is the registry beside the login in force (in memory when the
// server follows no login file: tests that SetCredentials directly).
func (s *Server) devices() *Devices {
	s.credsMu.RLock()
	ref := s.credsRef
	s.credsMu.RUnlock()
	path := ""
	if ref.RyshDir != "" {
		path = DevicesPathFor(ref.Path())
	}
	s.reach.mu.Lock()
	defer s.reach.mu.Unlock()
	if s.reach.devs == nil || s.reach.devs.Path() != path {
		s.reach.devs = OpenDevices(path)
	}
	return s.reach.devs
}

// remoteAuditLog is the audit file in the login's rysh dir.
func (s *Server) remoteAuditLog() *remoteAudit {
	s.credsMu.RLock()
	dir := s.credsRef.RyshDir
	s.credsMu.RUnlock()
	s.reach.mu.Lock()
	defer s.reach.mu.Unlock()
	if s.reach.audit == nil || s.reach.auditDir != dir {
		s.reach.audit, s.reach.auditDir = newRemoteAudit(dir), dir
	}
	return s.reach.audit
}

// routeOf names the door a request came through, for the registry and audit:
// lan (S2), shared or private; relay frames are audited by the upstream actor.
func routeOf(r *http.Request) string {
	if arrivedLAN(r) {
		return "lan"
	}
	if arrivedShared(r) {
		return "shared"
	}
	return "private"
}

func (s *Server) auditRequest(r *http.Request, device, action, result, detail string) {
	s.remoteAuditLog().Write(AuditEntry{Device: device, Route: routeOf(r), Source: r.RemoteAddr, Action: action, Result: result, Detail: detail})
}

// httpScope is the scope an HTTP request needs ("" for none: the login
// endpoints, the app shell and /health).
func httpScope(r *http.Request) string {
	p := r.URL.Path
	switch {
	case p == "/health", strings.HasPrefix(p, "/api/auth/"), isAppShell(p):
		return ""
	case p == "/api/devices" || strings.HasPrefix(p, "/api/devices/"):
		return "admin"
	case p == "/api/ports" || strings.HasPrefix(p, "/api/ports/"):
		return "ports"
	case strings.HasPrefix(p, "/fs/"):
		return "files"
	case r.Method == http.MethodGet, r.Method == http.MethodHead, r.Method == http.MethodOptions:
		return "view"
	}
	return "control"
}

// wsViewCommands are the WebSocket commands a view device may send: they
// read, and change nothing another viewer sees.
var wsViewCommands = map[string]bool{
	"visible_panes": true, "board_get": true, "pane_timeline": true, "diff_files": true, "diff_file": true,
	"comment_list": true, "pr_status": true, "pr_conflicts": true, "merge_records": true,
	"agent_list": true, "humanoid_list": true, "share_list": true, "company_query": true,
}

// wsCommandScope is the scope a WebSocket command needs.
func wsCommandScope(action string) string {
	switch {
	case wsViewCommands[action]:
		return "view"
	case strings.HasPrefix(action, "webpane_"):
		return "browser"
	}
	return "control"
}

// may reports whether the client's device holds scope; the owner door holds
// every scope.
func (c *wsClient) may(scope string) bool {
	if c.ownerDoor {
		return true
	}
	c.devMu.Lock()
	defer c.devMu.Unlock()
	return c.device.Has(scope)
}

func (c *wsClient) deviceID() string {
	c.devMu.Lock()
	defer c.devMu.Unlock()
	return c.device.ID
}

// refuseCommand answers a command the client's scope does not cover, to that
// client only, and audits it.
func (s *Server) refuseCommand(c *wsClient, action, need string) {
	id := c.deviceID()
	if out, err := json.Marshal(map[string]any{"type": "command_refused", "data": map[string]any{
		"action": action, "need": need,
		"error": "this device may not " + strings.ReplaceAll(action, "_", " ") + ": it needs the " + need + " scope (the owner widens it in ##rysh web devices)",
	}}); err == nil {
		c.trySend(out)
	}
	s.remoteAuditLog().Write(AuditEntry{Device: id, Route: c.route, Source: c.source, Action: "scope_denied", Result: "refused", Detail: action + " needs " + need})
}

// trackDeviceConn records a device's socket, so a revoke can close it.
func (s *Server) trackDeviceConn(c *wsClient) {
	s.reach.mu.Lock()
	defer s.reach.mu.Unlock()
	if s.reach.conns == nil {
		s.reach.conns = map[*wsClient]struct{}{}
	}
	s.reach.conns[c] = struct{}{}
}

// dropDeviceConn forgets a closed socket and audits the disconnect.
func (s *Server) dropDeviceConn(c *wsClient) {
	s.reach.mu.Lock()
	_, ok := s.reach.conns[c]
	delete(s.reach.conns, c)
	s.reach.mu.Unlock()
	if ok {
		s.remoteAuditLog().Write(AuditEntry{Device: c.deviceID(), Route: c.route, Source: c.source, Action: "disconnect", Result: "ok"})
	}
}

func (s *Server) deviceConns() []*wsClient {
	s.reach.mu.Lock()
	defer s.reach.mu.Unlock()
	out := make([]*wsClient, 0, len(s.reach.conns))
	for c := range s.reach.conns {
		out = append(out, c)
	}
	return out
}

// closeDeviceConns closes the sockets and port forwards of device id (""
// closes every device's: revoke --all), after handing its web pane control
// locks back to the agent.
func (s *Server) closeDeviceConns(id string) {
	s.closeDeviceForwards(id)
	s.releaseDeviceWebPanes(id)
	for _, c := range s.deviceConns() {
		if id == "" || c.deviceID() == id {
			c.conn.Close()
		}
	}
}

// watchDeviceConns re-checks every device socket each deviceConnCheckEvery:
// the login file changed (a new key), or the row is no longer usable
// (revoked by another daemon, idle, expired), closes it; otherwise the
// socket takes the row's current scopes. Either way a device that may no
// longer drive loses its web pane control locks at once.
func (s *Server) watchDeviceConns(ctx context.Context) {
	t := time.NewTicker(deviceConnCheckEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		conns := s.deviceConns()
		if len(conns) == 0 {
			continue
		}
		creds := s.credentials()
		devs := s.devices()
		now := time.Now()
		for _, c := range conns {
			dev, err := devs.Check(c.deviceID())
			if err != nil || !c.tokenStillVerifies(creds, now) {
				if id := c.deviceID(); id != "" {
					s.releaseDeviceWebPanes(id)
				}
				c.conn.Close()
				continue
			}
			c.devMu.Lock()
			c.device = dev
			c.devMu.Unlock()
			if !dev.Has("browser") {
				s.releaseDeviceWebPanes(dev.ID) // M-2: may no longer drive a pane
			}
		}
	}
}

// tokenStillVerifies reports whether a token the client presented still
// verifies under the login in force and names the client's device: a
// rotated key or a removed login fails it.
func (c *wsClient) tokenStillVerifies(creds *Credentials, now time.Time) bool {
	if creds == nil {
		return false
	}
	id := c.deviceID()
	for _, tok := range c.tokens {
		if claims, err := parseJWT(creds.SigningKey(), tok, now); err == nil && claims.Jti == id {
			return true
		}
	}
	return false
}

// DeviceAdmin is the owner's device commands on one login.
type DeviceAdmin struct {
	ref   CredentialsRef
	devs  *Devices
	audit *remoteAudit
	max   []string
	srv   *Server // nil when no web server runs in this process
}

// DeviceAdmin returns the owner's device commands for this server's login.
func (s *Server) DeviceAdmin() *DeviceAdmin {
	s.credsMu.RLock()
	ref := s.credsRef
	s.credsMu.RUnlock()
	return &DeviceAdmin{ref: ref, devs: s.devices(), audit: s.remoteAuditLog(), max: s.RemoteRules().MaxScope, srv: s}
}

// NewDeviceAdmin is DeviceAdmin for a login with no web server running in
// this process (the TUI command while the UI is stopped, or served by
// another daemon).
func NewDeviceAdmin(ref CredentialsRef, maxScope []string) *DeviceAdmin {
	return &DeviceAdmin{ref: ref, devs: OpenDevices(DevicesPathFor(ref.Path())), audit: newRemoteAudit(ref.RyshDir), max: maxScope}
}

// Path is the registry file.
func (a *DeviceAdmin) Path() string { return a.devs.Path() }

// List returns the rows with the code fields cleared.
func (a *DeviceAdmin) List() ([]Device, error) {
	rows, err := a.devs.List()
	for i := range rows {
		rows[i].CodeSalt, rows[i].CodeHash = "", ""
	}
	return rows, err
}

// Approve is a host approval (the TUI, or the desktop app's own door).
func (a *DeviceAdmin) Approve(id, code string, scopes []string) (Device, error) {
	return a.approve(id, code, scopes, Approver{Host: true, MaxScope: a.max}, "host", "")
}

func (a *DeviceAdmin) approve(id, code string, scopes []string, by Approver, route, source string) (Device, error) {
	dev, err := a.devs.Approve(id, code, scopes, by)
	if err != nil {
		a.audit.Write(AuditEntry{Device: id, Route: route, Source: source, Action: "approve_refused", Result: "refused", Detail: err.Error()})
		return Device{}, err
	}
	a.audit.Write(AuditEntry{Device: id, Route: route, Source: source, Action: "approve", Result: "ok", Detail: strings.Join(dev.Scopes, ",")})
	return dev, nil
}

// Pair makes a host pairing code for scopes (##rysh web pair); the audit
// line names the pairing, never the code.
func (a *DeviceAdmin) Pair(scopes []string) (Pairing, string, error) {
	p, code, err := a.devs.NewPairing(scopes, a.max)
	if err != nil {
		a.audit.Write(AuditEntry{Route: "host", Action: "pair", Result: "refused", Detail: err.Error()})
		return Pairing{}, "", err
	}
	a.audit.Write(AuditEntry{Route: "host", Action: "pair", Result: "ok", Detail: p.ID + " " + strings.Join(p.Scopes, ",")})
	return p, code, nil
}

// Revoke revokes one device and closes its open sockets.
func (a *DeviceAdmin) Revoke(id string) (Device, error) {
	dev, err := a.devs.Revoke(id)
	if err != nil {
		return Device{}, err
	}
	a.audit.Write(AuditEntry{Device: id, Action: "revoke", Result: "ok"})
	if a.srv != nil {
		a.srv.closeDeviceConns(id)
	}
	return dev, nil
}

// RevokeAll revokes every device and rotates the signing key (R-4), so a
// token whose row was lost dies too. It reports how many rows it revoked.
func (a *DeviceAdmin) RevokeAll() (int, error) {
	if a.srv != nil && a.ref.RyshDir == "" {
		a.srv.rotateMemoryKey()
	} else if _, err := RotateSigningKeyFor(a.ref); err != nil {
		return 0, err
	}
	a.audit.Write(AuditEntry{Action: "rotate", Result: "ok", Detail: "signing key"})
	n, err := a.devs.RevokeAll()
	if err != nil {
		return 0, err
	}
	a.audit.Write(AuditEntry{Action: "revoke_all", Result: "ok", Detail: itoa(n) + " devices"})
	if a.srv != nil {
		a.srv.closeDeviceConns("")
	}
	return n, nil
}

// PasswordChanged revokes every row after a new password (which already
// minted a new key), so the list says what the key already did.
func (a *DeviceAdmin) PasswordChanged() {
	n, err := a.devs.RevokeAll()
	if err != nil {
		a.audit.Write(AuditEntry{Action: "revoke_all", Result: "error", Detail: err.Error()})
		return
	}
	a.audit.Write(AuditEntry{Action: "revoke_all", Result: "ok", Detail: itoa(n) + " devices, password change"})
	if a.srv != nil {
		a.srv.closeDeviceConns("")
	}
}

// AuditHealth is the audit file's failed writes and last error.
func (a *DeviceAdmin) AuditHealth() (int, string) { return a.audit.Health() }

// rotateMemoryKey gives in-memory credentials (no login file) a new key.
func (s *Server) rotateMemoryKey() {
	s.credsMu.Lock()
	defer s.credsMu.Unlock()
	if s.creds == nil {
		return
	}
	if secret, err := newSigningKey(); err == nil {
		c := *s.creds
		c.Secret = secret
		s.creds = &c
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// registerDevicesAPI mounts the web Devices API. Every route needs the admin
// scope (authMiddleware), except on the owner door, where the desktop app on
// this machine approves as the host.
func (s *Server) registerDevicesAPI(r gin.IRouter) {
	r.GET("/api/devices", s.handleDevicesList)
	r.POST("/api/devices/approve", s.handleDevicesApprove)
	r.POST("/api/devices/revoke", s.handleDevicesRevoke)
	r.POST("/api/devices/revoke_all", s.handleDevicesRevokeAll)
}

func (s *Server) handleDevicesList(c *gin.Context) {
	rows, err := s.DeviceAdmin().List()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	n, last := s.remoteAuditLog().Health()
	c.JSON(http.StatusOK, gin.H{"devices": rows, "audit_failures": n, "audit_error": last})
}

type devicesRequest struct {
	DeviceID string   `json:"device_id"`
	Code     string   `json:"code"`
	Scopes   []string `json:"scopes"`
}

func (s *Server) handleDevicesApprove(c *gin.Context) {
	var req devicesRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	_, owner := c.Get(ctxOwnerKey)
	by := Approver{Host: owner, Admin: true, MaxScope: s.RemoteRules().MaxScope}
	dev, err := s.DeviceAdmin().approve(req.DeviceID, req.Code, req.Scopes, by, routeOf(c.Request), c.Request.RemoteAddr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	dev.CodeSalt, dev.CodeHash = "", ""
	c.JSON(http.StatusOK, gin.H{"device": dev})
}

func (s *Server) handleDevicesRevoke(c *gin.Context) {
	var req devicesRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	dev, err := s.DeviceAdmin().Revoke(req.DeviceID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"device": dev})
}

func (s *Server) handleDevicesRevokeAll(c *gin.Context) {
	n, err := s.DeviceAdmin().RevokeAll()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"revoked": n})
}

// errNoLogin: the request presents no token that verifies.
var errNoLogin = errors.New("no login")
