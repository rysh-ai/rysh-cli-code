// SPDX-License-Identifier: Apache-2.0

package web

// Design 147 LAN-DOOR (security-lead-rysh-code 16153): the desktop app pairs
// to another machine's lan door with the host-made pairing code alone, so a
// pasted link never makes it send the password to whoever the link names
// (L-2), and the lan door speaks TLS 1.3 only, so a pin match is the server's
// signature over this client's fresh random (condition 1).

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func pairPost(t *testing.T, c *http.Client, url, body string) (int, loginReply) {
	t.Helper()
	resp, err := c.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var r loginReply
	_ = json.NewDecoder(resp.Body).Decode(&r)
	return resp.StatusCode, r
}

// A TLS 1.2 client gets no handshake from the lan door; TLS 1.3 does.
func TestLANDoorSpeaksTLS13Only(t *testing.T) {
	x := startReachServer(t)
	port, _ := x.startLAN(t)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	dial := func(max uint16) error {
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", addr,
			&tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12, MaxVersion: max}) // the pin is not under test here
		if err == nil {
			conn.Close()
		}
		return err
	}
	if err := dial(tls.VersionTLS12); err == nil {
		t.Fatal("the lan door completed a TLS 1.2 handshake")
	}
	if err := dial(tls.VersionTLS13); err != nil {
		t.Fatalf("TLS 1.3 handshake: %v", err)
	}
}

// Through the lan door the pairing code alone gives an approved device at the
// pairing's scopes; the code is used up and never written to the audit.
func TestLANPairLoginNeedsOnlyTheCode(t *testing.T) {
	x := startReachServer(t)
	port, fp := x.startLAN(t)
	base := fmt.Sprintf("https://127.0.0.1:%d", port)
	c := pinnedClient(fp)
	_, code, err := x.s.DeviceAdmin().Pair([]string{"view", "control"})
	if err != nil {
		t.Fatal(err)
	}
	st, r := pairPost(t, c, base+"/api/auth/pair", `{"device_name":"desk","pair_code":`+jsonQuote(code)+`}`)
	if st != http.StatusOK || r.Pending || r.Token == "" || r.Code != "" {
		t.Fatalf("lan pair = %d %+v, want an approved device and no approval code", st, r)
	}
	if got, _ := lanGet(t, c, base+"/api/env", r.Token); got != http.StatusOK {
		t.Fatalf("paired device on lan /api/env = %d, want 200", got)
	}
	if st, r := pairPost(t, c, base+"/api/auth/pair", `{"pair_code":`+jsonQuote(code)+`}`); st == http.StatusOK || r.Token != "" {
		t.Fatalf("a used pairing code paired again: %d %+v", st, r)
	}
	data, _ := os.ReadFile(filepath.Join(x.dir, "audit", "remote.jsonl"))
	if !strings.Contains(string(data), `"action":"paired"`) || !strings.Contains(string(data), `"route":"lan"`) || strings.Contains(string(data), code) {
		t.Fatalf("audit: want a paired line on route lan and never the code:\n%s", data)
	}
}

// The code-only pair is the lan door's alone: on the shared door it is
// refused and the code stays open, so it still pairs on the lan door after.
func TestPairLoginIsRefusedOffTheLanDoor(t *testing.T) {
	x := startReachServer(t)
	port, fp := x.startLAN(t)
	_, code, err := x.s.DeviceAdmin().Pair([]string{"view"})
	if err != nil {
		t.Fatal(err)
	}
	plain := &http.Client{Timeout: 5 * time.Second}
	if st, r := pairPost(t, plain, x.url("/api/auth/pair"), `{"pair_code":`+jsonQuote(code)+`}`); st == http.StatusOK || r.Token != "" {
		t.Fatalf("pair on the shared door = %d %+v, want refused", st, r)
	}
	st, r := pairPost(t, pinnedClient(fp), fmt.Sprintf("https://127.0.0.1:%d/api/auth/pair", port), `{"pair_code":`+jsonQuote(code)+`}`)
	if st != http.StatusOK || r.Token == "" {
		t.Fatalf("the code after a shared-door try = %d %+v, want still open on the lan door", st, r)
	}
}

// A wrong code gives no token and counts as a failed login, so past the limit
// even a right code is turned away (no guessing).
func TestLANPairWrongCodeCountsAsAFailedLogin(t *testing.T) {
	x := startReachServer(t)
	port, fp := x.startLAN(t)
	base := fmt.Sprintf("https://127.0.0.1:%d", port)
	c := pinnedClient(fp)
	_, code, err := x.s.DeviceAdmin().Pair([]string{"view"})
	if err != nil {
		t.Fatal(err)
	}
	wrong := strings.Repeat("0", len(code))
	st, r := pairPost(t, c, base+"/api/auth/pair", `{"pair_code":`+jsonQuote(wrong)+`}`)
	if st == http.StatusOK || r.Token != "" {
		t.Fatalf("wrong code = %d %+v, want refused", st, r)
	}
	if st == http.StatusNotFound {
		t.Fatalf("wrong code = 404: no pair endpoint on the lan door")
	}
	for i := 1; i < loginFailMax; i++ {
		pairPost(t, c, base+"/api/auth/pair", `{"pair_code":`+jsonQuote(wrong)+`}`)
	}
	if st, r := pairPost(t, c, base+"/api/auth/pair", `{"pair_code":`+jsonQuote(code)+`}`); st != http.StatusTooManyRequests || r.Token != "" {
		t.Fatalf("right code past the failed-login limit = %d %+v, want 429", st, r)
	}
}
