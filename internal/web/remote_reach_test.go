// SPDX-License-Identifier: Apache-2.0

package web

// Design 119 S1 on the live doors: device approval, per-device scoped tokens,
// revoke, key rotation, the /ws Origin check before the token, the Host check
// and the audit file. Real listeners, a real login file and a real registry.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

type reachFixture struct {
	s       *Server
	dir     string
	private int
	shared  int
	dials   *atomic.Int64 // device sockets reachDial opened on the shared door
}

// reachDials maps a live fixture's shared door port to its dial count, so
// reachDial (which gets only the port) counts the sockets the server will
// write connect and disconnect lines for. The owner door writes none.
var reachDials sync.Map // int -> *atomic.Int64

// reachBindTries bounds how often the fixture picks a door's port again.
const reachBindTries = 5

func startReachServer(t *testing.T) *reachFixture {
	t.Helper()
	return startReachServerWith(t, nil)
}

// startReachServerWith is startReachServer with setup run on the server
// before Start, for fields the handlers read without a lock.
func startReachServerWith(t *testing.T, setup func(*Server)) *reachFixture {
	t.Helper()
	return startReachServerPorts(t, setup, freePort)
}

// startReachServerPorts is startReachServerWith with the port picker named,
// so a test can hand the fixture a port that is already taken.
func startReachServerPorts(t *testing.T, setup func(*Server), pick func(*testing.T) int) *reachFixture {
	t.Helper()
	nc := startInProcessNATS(t)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	dir := t.TempDir()
	if _, err := SaveCredentials(dir, "halil", "s3cret"); err != nil {
		t.Fatal(err)
	}
	x := &reachFixture{dir: dir}
	// pick releases its port before the bind, so another test or process can
	// take it in between: a door that finds its port in use picks again.
	for try := 1; ; try++ {
		x.private = pick(t)
		x.s = NewServer(x.private, "reach", pub, nc, pub.Codecs())
		x.s.SetHost("127.0.0.1")
		x.s.SetControl(true)
		x.s.TrackCredentialsRef(ProjectCredentials(dir))
		if setup != nil {
			setup(x.s)
		}
		err := x.s.Start()
		if err == nil {
			break
		}
		if try == reachBindTries || !errors.Is(err, syscall.EADDRINUSE) {
			t.Fatalf("Start: %v", err)
		}
	}
	t.Cleanup(func() { _ = x.s.Stop() })
	// Runs before Stop and after every reachDial socket is closed (cleanups run
	// last-registered first): the server writes a device's disconnect line when
	// its read loop sees the close, so wait for it before t.TempDir is removed.
	t.Cleanup(func() {
		waitAuditBalanced(t, dir, func() int {
			if x.dials == nil {
				return 0
			}
			return int(x.dials.Load())
		})
		reachDials.Delete(x.shared)
	})
	waitForHTTP(t, fmt.Sprintf("http://127.0.0.1:%d/health", x.private))
	for try := 1; ; try++ {
		x.shared = pick(t)
		err := x.s.StartShared("127.0.0.1", x.shared)
		if err == nil {
			break
		}
		if try == reachBindTries || !errors.Is(err, syscall.EADDRINUSE) {
			t.Fatalf("StartShared: %v", err)
		}
	}
	waitForHTTP(t, fmt.Sprintf("http://127.0.0.1:%d/health", x.shared))
	x.dials = new(atomic.Int64)
	reachDials.Store(x.shared, x.dials)
	return x
}

func (x *reachFixture) url(path string) string {
	return fmt.Sprintf("http://127.0.0.1:%d%s", x.shared, path)
}

type loginReply struct {
	Token    string `json:"token"`
	Pending  bool   `json:"pending"`
	DeviceID string `json:"device_id"`
	Code     string `json:"code"`
	Error    string `json:"error"`
}

// reachClientTimeout bounds one fixture request or dial. Login runs bcrypt;
// under go test -race -count=3 at load1 ~20 it passed 5 s (LOW-F1, v0.2.30
// F2 race-web parts 1 and 2), so the bound is wide: it only stops a hang.
const reachClientTimeout = 30 * time.Second

func (x *reachFixture) login(t *testing.T) loginReply {
	t.Helper()
	resp, err := (&http.Client{Timeout: reachClientTimeout}).Post(x.url("/api/auth/login"), "application/json",
		strings.NewReader(`{"username":"halil","password":"s3cret","device_name":"test phone"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var r loginReply
	_ = json.NewDecoder(resp.Body).Decode(&r)
	if resp.StatusCode != http.StatusOK || r.Token == "" {
		t.Fatalf("login = %d %+v", resp.StatusCode, r)
	}
	return r
}

// approved logs in and approves the device on the host with scopes.
func (x *reachFixture) approved(t *testing.T, scopes ...string) loginReply {
	t.Helper()
	r := x.login(t)
	if _, err := x.s.DeviceAdmin().Approve(r.DeviceID, r.Code, scopes); err != nil {
		t.Fatalf("host approve: %v", err)
	}
	return r
}

func reachDo(t *testing.T, method, url, token, body string, hdr map[string]string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Timeout: reachClientTimeout}).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// reachDial opens /ws on port and closes the socket when the test ends, so a
// failing test never leaves one open behind it.
func reachDial(t *testing.T, port int, token string, hdr http.Header) (*websocket.Conn, int, error) {
	t.Helper()
	protos := []string{TokenSubprotocol}
	if token != "" {
		protos = append(protos, TokenSubprotocolPrefix+token)
	}
	d := websocket.Dialer{Subprotocols: protos, HandshakeTimeout: reachClientTimeout}
	conn, resp, err := d.Dial(fmt.Sprintf("ws://127.0.0.1:%d/ws?stream=0", port), hdr)
	code := 0
	if resp != nil {
		code = resp.StatusCode
	}
	if conn != nil {
		if n, ok := reachDials.Load(port); ok {
			n.(*atomic.Int64).Add(1)
		}
		t.Cleanup(func() { conn.Close() })
	}
	return conn, code, err
}

func TestLoginCreatesAPendingDeviceThatCanDoNothingUntilApproved(t *testing.T) {
	x := startReachServer(t)
	r := x.login(t)
	if !r.Pending || !regexp.MustCompile(`^d-[0-9a-f]{8}$`).MatchString(r.DeviceID) || !regexp.MustCompile(`^[0-9]{6}$`).MatchString(r.Code) {
		t.Fatalf("login reply = %+v, want a pending device with an id and a code", r)
	}
	if code, body := reachDo(t, "GET", x.url("/api/env"), r.Token, "", nil); code != http.StatusForbidden || !strings.Contains(body, "device_pending") {
		t.Fatalf("pending device GET /api/env = %d %s, want 403 device_pending", code, body)
	}
	if _, code, err := reachDial(t, x.shared, r.Token, nil); err == nil || code != http.StatusForbidden {
		t.Fatalf("pending device /ws = %d %v, want 403", code, err)
	}
	if _, body := reachDo(t, "GET", x.url("/api/auth/status"), r.Token, "", nil); !strings.Contains(body, `"pending":true`) || !strings.Contains(body, r.DeviceID) {
		t.Fatalf("status for a pending device = %s", body)
	}
	if _, err := x.s.DeviceAdmin().Approve(r.DeviceID, r.Code, nil); err != nil {
		t.Fatal(err)
	}
	if code, _ := reachDo(t, "GET", x.url("/api/env"), r.Token, "", nil); code != http.StatusOK {
		t.Fatalf("approved device GET /api/env = %d", code)
	}
	conn, code, err := reachDial(t, x.shared, r.Token, nil)
	if err != nil {
		t.Fatalf("approved device /ws = %d %v", code, err)
	}
	conn.Close()
	// The server writes the connect line after the upgrade has answered and the
	// disconnect line when its read loop sees the close; wait for both so
	// neither lands while t.TempDir is being removed.
	waitAudit(t, x.dir, "connect", r.DeviceID)
	waitAudit(t, x.dir, "disconnect", r.DeviceID)
}

// R-1: a token from before S1 (no device id) has no registry row and dies.
func TestPreS1TokenIsRefused(t *testing.T) {
	x := startReachServer(t)
	creds, err := LoadCredentials(x.dir)
	if err != nil {
		t.Fatal(err)
	}
	old, _ := signJWT(creds.SigningKey(), "halil", time.Now(), 30*24*time.Hour)
	if code, _ := reachDo(t, "GET", x.url("/api/env"), old, "", nil); code != http.StatusUnauthorized {
		t.Fatalf("pre-S1 token = %d, want 401", code)
	}
	if _, code, err := reachDial(t, x.shared, old, nil); err == nil || code != http.StatusUnauthorized {
		t.Fatalf("pre-S1 token on /ws = %d %v, want 401", code, err)
	}
}

// A view device watches; its command frames and writes are refused visibly.
func TestViewDeviceIsRefusedVisiblyAndAudited(t *testing.T) {
	x := startReachServer(t)
	r := x.approved(t)
	if code, body := reachDo(t, "POST", x.url("/api/push/unsubscribe"), r.Token, "{}", nil); code != http.StatusForbidden || !strings.Contains(body, `"need":"control"`) {
		t.Fatalf("view device POST = %d %s, want 403 need control", code, body)
	}
	if code, body := reachDo(t, "GET", x.url("/fs/list?pane=p1&path=."), r.Token, "", nil); code != http.StatusForbidden || !strings.Contains(body, `"need":"files"`) {
		t.Fatalf("view device /fs = %d %s, want 403 need files", code, body)
	}
	conn, code, err := reachDial(t, x.shared, r.Token, nil)
	if err != nil {
		t.Fatalf("view /ws = %d %v", code, err)
	}
	defer conn.Close()
	if err := conn.WriteJSON(map[string]any{"type": "command", "data": map[string]any{"action": "submit_input", "params": map[string]any{"pane_id": "p1", "input": "rm -rf /"}}}); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("no command_refused frame: %v", err)
		}
		var f struct {
			Type string         `json:"type"`
			Data map[string]any `json:"data"`
		}
		_ = json.Unmarshal(data, &f)
		if f.Type == "command_refused" {
			if f.Data["action"] != "submit_input" || f.Data["need"] != "control" || f.Data["error"] == "" {
				t.Fatalf("command_refused = %v", f.Data)
			}
			break
		}
	}
	if !auditHas(t, x.dir, "scope_denied", r.DeviceID) {
		t.Fatal("no scope_denied audit line")
	}
}

// R-2 over HTTP: an admin device approves with id + code; a view device and a
// pending device cannot approve at all.
func TestAdminDeviceApprovesOverHTTP(t *testing.T) {
	x := startReachServer(t)
	admin := x.approved(t, "view", "admin")
	viewer := x.approved(t)
	newcomer := x.login(t)
	body := func(code string) string {
		return fmt.Sprintf(`{"device_id":%q,"code":%q,"scopes":["view","control"]}`, newcomer.DeviceID, code)
	}
	for name, tok := range map[string]string{"view": viewer.Token, "pending": newcomer.Token} {
		if code, _ := reachDo(t, "POST", x.url("/api/devices/approve"), tok, body(newcomer.Code), nil); code != http.StatusForbidden {
			t.Fatalf("%s device approving = %d, want 403", name, code)
		}
	}
	if code, _ := reachDo(t, "POST", x.url("/api/devices/approve"), admin.Token, `{"code":"`+newcomer.Code+`"}`, nil); code == http.StatusOK {
		t.Fatal("a code without its device id approved something")
	}
	if code, b := reachDo(t, "POST", x.url("/api/devices/approve"), admin.Token, body(newcomer.Code), nil); code != http.StatusOK {
		t.Fatalf("admin approve = %d %s", code, b)
	}
	if code, _ := reachDo(t, "POST", x.url("/api/push/unsubscribe"), newcomer.Token, "{}", nil); code == http.StatusForbidden {
		t.Fatal("the approved scopes (control) did not apply")
	}
	code, list := reachDo(t, "GET", x.url("/api/devices"), admin.Token, "", nil)
	if code != http.StatusOK || !strings.Contains(list, newcomer.DeviceID) || strings.Contains(list, "code_hash") || strings.Contains(list, "code_salt") {
		t.Fatalf("GET /api/devices = %d %s", code, list)
	}
}

// Revoke closes the device's open socket within 1 s, in this process or from
// another daemon sharing the login, and the next request gets 401.
func TestRevokeClosesTheSocketWithinASecond(t *testing.T) {
	x := startReachServer(t)
	for _, from := range []string{"this daemon", "another daemon"} {
		r := x.approved(t)
		conn, code, err := reachDial(t, x.shared, r.Token, nil)
		if err != nil {
			t.Fatalf("%s: /ws = %d %v", from, code, err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		closed := make(chan struct{})
		go func() {
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					close(closed)
					return
				}
			}
		}()
		start := time.Now()
		if from == "this daemon" {
			_, err = x.s.DeviceAdmin().Revoke(r.DeviceID)
		} else {
			_, err = OpenDevices(filepath.Join(x.dir, "web-devices.json")).Revoke(r.DeviceID)
		}
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-closed:
		case <-time.After(1500 * time.Millisecond):
			t.Fatalf("%s: socket still open %v after revoke", from, time.Since(start))
		}
		conn.Close()
		if code, _ := reachDo(t, "GET", x.url("/api/env"), r.Token, "", nil); code != http.StatusUnauthorized {
			t.Fatalf("%s: request after revoke = %d, want 401", from, code)
		}
	}
	if !auditHas(t, x.dir, "revoke", "") {
		t.Fatal("no revoke audit line")
	}
}

// R-4: revoke-all and a password change rotate the signing key, so an old
// token dies even when its registry row is put back.
func TestRevokeAllAndPasswordChangeKillOldTokensByKey(t *testing.T) {
	x := startReachServer(t)
	r := x.approved(t)
	before, _ := LoadCredentials(x.dir)
	if _, err := x.s.DeviceAdmin().RevokeAll(); err != nil {
		t.Fatal(err)
	}
	after, _ := LoadCredentials(x.dir)
	if bytes.Equal(before.SigningKey(), after.SigningKey()) || after.PasswordHash != before.PasswordHash {
		t.Fatal("revoke-all did not rotate the signing key while keeping the password")
	}
	unrevokeAll(t, filepath.Join(x.dir, "web-devices.json"))
	if code, _ := reachDo(t, "GET", x.url("/api/env"), r.Token, "", nil); code != http.StatusUnauthorized {
		t.Fatalf("old token after revoke-all with its row restored = %d, want 401", code)
	}

	r2 := x.approved(t)
	if _, err := SaveCredentials(x.dir, "halil", "n3w-pass"); err != nil {
		t.Fatal(err)
	}
	unrevokeAll(t, filepath.Join(x.dir, "web-devices.json"))
	if code, _ := reachDo(t, "GET", x.url("/api/env"), r2.Token, "", nil); code != http.StatusUnauthorized {
		t.Fatalf("old token after a password change with its row present = %d, want 401", code)
	}
}

// R-3: a foreign Origin on /ws is refused before any token is read (403, not
// 401, with no token at all); a missing Origin reaches token auth. Both doors.
func TestWSOriginIsCheckedBeforeTheToken(t *testing.T) {
	x := startReachServer(t)
	r := x.approved(t)
	foreign := http.Header{"Origin": {"http://evil.example"}}
	if _, code, err := reachDial(t, x.shared, "", foreign); err == nil || code != http.StatusForbidden {
		t.Fatalf("shared: foreign Origin, no token = %d %v, want 403", code, err)
	}
	if _, code, err := reachDial(t, x.shared, r.Token, foreign); err == nil || code != http.StatusForbidden {
		t.Fatalf("shared: foreign Origin, valid token = %d %v, want 403", code, err)
	}
	if _, code, err := reachDial(t, x.shared, "", nil); err == nil || code != http.StatusUnauthorized {
		t.Fatalf("shared: no Origin, no token = %d %v, want 401 (token auth decides)", code, err)
	}
	if conn, code, err := reachDial(t, x.shared, r.Token, nil); err != nil {
		t.Fatalf("shared: no Origin, valid token = %d %v", code, err)
	} else {
		conn.Close()
	}
	same := http.Header{"Origin": {fmt.Sprintf("http://127.0.0.1:%d", x.shared)}}
	if conn, code, err := reachDial(t, x.shared, r.Token, same); err != nil {
		t.Fatalf("shared: own Origin = %d %v", code, err)
	} else {
		conn.Close()
	}
	priv := controlSecretHeaders()
	priv.Set("Origin", "http://evil.example")
	if _, code, err := reachDial(t, x.private, "", priv); err == nil || code != http.StatusForbidden {
		t.Fatalf("private: foreign Origin with the control secret = %d %v, want 403", code, err)
	}
}

// The Host check: a direct request must name this listener (an IP literal,
// localhost or this machine's name, with the port). A rebinding page's
// hostname is refused on both doors; a forwarded request is not checked here.
func TestHostOutsideTheAllowlistIsRefusedOnBothDoors(t *testing.T) {
	x := startReachServer(t)
	for _, port := range []int{x.private, x.shared} {
		u := fmt.Sprintf("http://127.0.0.1:%d/health", port)
		if code, _ := reachDo(t, "GET", u, "", "", map[string]string{"Host": fmt.Sprintf("rebind.evil.example:%d", port)}); code != http.StatusForbidden {
			t.Errorf(":%d foreign Host = %d, want 403", port, code)
		}
		if code, _ := reachDo(t, "GET", u, "", "", map[string]string{"Host": fmt.Sprintf("localhost:%d", port)}); code != http.StatusOK {
			t.Errorf(":%d localhost Host = %d, want 200", port, code)
		}
	}
	u := fmt.Sprintf("http://127.0.0.1:%d/health", x.shared)
	if code, _ := reachDo(t, "GET", u, "", "", map[string]string{"Host": "127.0.0.1:1"}); code != http.StatusForbidden {
		t.Errorf("shared: right IP, wrong port = %d, want 403", code)
	}
	if code, _ := reachDo(t, "GET", u, "", "", map[string]string{"Host": "tunnel.example", "X-Forwarded-For": "1.2.3.4"}); code != http.StatusOK {
		t.Errorf("shared: forwarded request = %d, want 200 (proxies keep their own Host)", code)
	}
}

// One audit line per login, approval, connect and revoke; no token or code.
func TestAuditLinesCarryDeviceIDsOnly(t *testing.T) {
	x := startReachServer(t)
	r := x.approved(t)
	conn, _, err := reachDial(t, x.shared, r.Token, nil)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	waitAudit(t, x.dir, "connect", r.DeviceID)
	waitAudit(t, x.dir, "disconnect", r.DeviceID)
	if _, err := x.s.DeviceAdmin().Revoke(r.DeviceID); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"pending", "approve", "connect", "revoke"} {
		if !auditHas(t, x.dir, a, r.DeviceID) {
			t.Errorf("no %s line for %s", a, r.DeviceID)
		}
	}
	raw, _ := os.ReadFile(filepath.Join(x.dir, "audit", "remote.jsonl"))
	if strings.Contains(string(raw), r.Token) || strings.Contains(string(raw), r.Code) {
		t.Fatal("the audit file holds the token or the code")
	}
}

// remote.require_device_approval: false (and no org file requiring it): a
// login is a view device at once.
func TestApprovalOffByPolicyGivesAViewDevice(t *testing.T) {
	x := startReachServer(t)
	x.s.SetRemoteRules(RemoteRules{RequireDeviceApproval: false, MaxScope: []string{"view", "control"}})
	r := x.login(t)
	if r.Pending {
		t.Fatal("pending with approval off")
	}
	if code, _ := reachDo(t, "GET", x.url("/api/env"), r.Token, "", nil); code != http.StatusOK {
		t.Fatalf("GET = %d", code)
	}
	if code, _ := reachDo(t, "POST", x.url("/api/push/unsubscribe"), r.Token, "{}", nil); code != http.StatusForbidden {
		t.Fatalf("POST with view = %d, want 403", code)
	}
	if _, err := x.s.DeviceAdmin().Approve("d-x", "000000", []string{"admin"}); err == nil {
		t.Fatal("an approval above max_scope was accepted")
	}
}

// waitAudit waits for an audit line the server writes after the client has its
// answer (the connect line follows the websocket upgrade), and fails after 5 s.
func waitAudit(t *testing.T, dir, action, device string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !auditHas(t, dir, action, device) {
		if time.Now().After(deadline) {
			t.Fatalf("no %s line for %s after 5s", action, device)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitAuditBalanced waits until the audit file has a connect line for each of
// the dials and as many disconnect lines as connect lines: every device socket
// the server opened has been closed and written down. The server writes the
// connect line after the upgrade, so 0 = 0 is not enough while a dial is still
// to be written (REACH-CLEANUP-RACE). It fails after 5 s.
func waitAuditBalanced(t *testing.T, dir string, dials func() int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		connects, disconnects := auditCount(dir, "connect"), auditCount(dir, "disconnect")
		if connects >= dials() && connects == disconnects {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("audit after 5s: %d connect lines for %d dials, %d disconnect lines", connects, dials(), disconnects)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func auditCount(dir, action string) int {
	raw, err := os.ReadFile(filepath.Join(dir, "audit", "remote.jsonl"))
	if err != nil {
		return 0
	}
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var e AuditEntry
		if json.Unmarshal([]byte(line), &e) == nil && e.Action == action {
			n++
		}
	}
	return n
}

func auditHas(t *testing.T, dir, action, device string) bool {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "audit", "remote.jsonl"))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var e AuditEntry
		if json.Unmarshal([]byte(line), &e) == nil && e.Action == action && (device == "" || e.Device == device) {
			return true
		}
	}
	return false
}

// unrevokeAll puts every row back to approved, as a lost or rolled-back
// registry would: the key rotation alone must still refuse old tokens.
func unrevokeAll(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f map[string]any
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	for _, d := range f["devices"].([]any) {
		delete(d.(map[string]any), "revoked_at")
	}
	out, _ := json.Marshal(f)
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// An open socket is re-checked against the key in force, not the
// credentials object: setting the same login again keeps it, a rotated key
// alone (the device row untouched) closes it within a second.
func TestDeviceSocketFollowsTheKeyNotTheCredentialsObject(t *testing.T) {
	x := startReachServer(t)
	r := x.approved(t)
	conn, code, err := reachDial(t, x.shared, r.Token, nil)
	if err != nil {
		t.Fatalf("/ws = %d %v", code, err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	closed := make(chan struct{})
	go func() {
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				close(closed)
				return
			}
		}
	}()
	same := *x.s.credentials()
	x.s.SetCredentials(&same)
	select {
	case <-closed:
		t.Fatal("setting the same login again closed an approved device's socket")
	case <-time.After(1200 * time.Millisecond):
	}
	if _, err := RotateSigningKeyFor(ProjectCredentials(x.dir)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-closed:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("socket still open after the signing key was rotated")
	}
}

// freePort closes its port before the server binds it, so another test (or
// process) can take it in between; with t.Parallel that is a flake. The
// fixture picks again when a door cannot bind. Both doors here are first
// handed a port that is held open for the whole test.
func TestReachFixturePicksAgainWhenAPortIsTaken(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot reserve a port: %v", err)
	}
	defer held.Close()
	taken := held.Addr().(*net.TCPAddr).Port
	calls := 0
	pick := func(t *testing.T) int {
		calls++
		if calls <= 2 {
			return taken
		}
		return freePort(t)
	}
	x := startReachServerPorts(t, nil, pick)
	if x.private == taken || x.shared == taken {
		t.Fatalf("fixture kept the taken port %d: private %d shared %d", taken, x.private, x.shared)
	}
	if code, _ := reachDo(t, "GET", x.url("/health"), "", "", nil); code != 200 {
		t.Fatalf("shared /health = %d", code)
	}
}

// The reach fixture's cleanup waits for the server's own late audit writes:
// a device socket's disconnect line is written when the server's read loop
// sees the close, which can be after the test has returned. Without the wait
// that write lands while t.TempDir is being removed ("directory not empty",
// CLI BATCH 8 and 8b). Each run dials, closes and returns at once. The runs
// are parallel: each has its own server, login file and ports.
func TestReachFixtureCleanupWaitsForLateAuditWrites(t *testing.T) {
	for i := 0; i < 60; i++ {
		t.Run(fmt.Sprintf("run-%02d", i), func(t *testing.T) {
			t.Parallel()
			x := startReachServer(t)
			r := x.approved(t)
			conn, code, err := reachDial(t, x.shared, r.Token, nil)
			if err != nil {
				t.Fatalf("/ws = %d %v", code, err)
			}
			conn.Close()
		})
	}
}

// REACH-CLEANUP-RACE (AFFECTED 2026-12-22, run-30 "directory not empty"): the
// server writes a device's connect line only after the upgrade, so a test that
// dials and closes at once can reach its cleanup before either line is
// written. 0 connect lines = 0 disconnect lines is not balanced while a dial
// is still to be written down: the wait holds until every dial has its lines.
func TestWaitAuditBalancedWaitsForEveryDialsLines(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "audit"), 0o700); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		time.Sleep(200 * time.Millisecond)
		var b bytes.Buffer
		for _, a := range []string{"connect", "disconnect"} {
			line, _ := json.Marshal(AuditEntry{Device: "d-00000001", Action: a, Result: "ok"})
			b.Write(append(line, '\n'))
		}
		_ = os.WriteFile(filepath.Join(dir, "audit", "remote.jsonl"), b.Bytes(), 0o600)
	}()
	waitAuditBalanced(t, dir, func() int { return 1 })
	got := auditCount(dir, "connect")
	<-done
	if got != 1 {
		t.Fatalf("waitAuditBalanced returned with %d connect lines, want it to wait for the 1 dial", got)
	}
}
