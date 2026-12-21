// SPDX-License-Identifier: Apache-2.0

package web

// PREVIEW a, open on phone (sprint 0.2.26, for boat-web): GET
// /api/ports/preview-qr?port=N answers the lan route's URL with the port to
// preview in the fragment, and a QR of it, so a phone on the LAN opens the web
// UI at that preview. It opens no forward and carries no token, pairing code,
// ticket or cookie (security-lead 15452/15455); the phone signs in as usual.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/ownports"
	"github.com/rysh-ai/rysh-cli-code/internal/paneports"
)

type previewQRReply struct {
	URL   string `json:"url"`
	PNG   string `json:"png"`
	Error string `json:"error"`
}

func getPreviewQR(t *testing.T, url, token string) (int, http.Header, string, previewQRReply) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var r previewQRReply
	_ = json.Unmarshal(b, &r)
	return resp.StatusCode, resp.Header, string(b), r
}

func TestPortsPreviewQRPointsThePhoneAtTheLanRoute(t *testing.T) {
	x := startReachServer(t)
	own := freePort(t)
	t.Cleanup(ownports.Register(own))
	x.s.SetPortRoots(func() map[string]int { return map[string]int{"p1": 100} })
	x.s.SetPortScanner(func(map[string]int) ([]paneports.Listener, error) {
		return []paneports.Listener{
			{Port: 5173, Addr: "127.0.0.1", Pane: "p1", PID: 110, Command: "vite"},
			{Port: own, Addr: "127.0.0.1", Pane: "p1", PID: 110, Command: "rysh"},
			{Port: 8081, Addr: "192.168.1.20", Pane: "p1", PID: 111, Command: "node"},
		}, nil
	})
	ports := x.approved(t, "view", "ports")
	q := func(port string) string { return x.url("/api/ports/preview-qr?port=" + port) }

	// No lan door: nothing to point a phone at.
	if code, _, body, _ := getPreviewQR(t, q("5173"), ports.Token); code != http.StatusNotFound {
		t.Fatalf("preview-qr with no lan door = %d %s, want 404", code, body)
	}

	lanPort, _ := x.startLAN(t)
	code, hdr, body, r := getPreviewQR(t, q("5173"), ports.Token)
	if code != http.StatusOK {
		t.Fatalf("preview-qr = %d %s, want 200", code, body)
	}
	if hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("preview-qr Cache-Control = %q, want no-store", hdr.Get("Cache-Control"))
	}
	if want := fmt.Sprintf("https://127.0.0.1:%d/#ports?preview=5173", lanPort); r.URL != want {
		t.Fatalf("preview-qr url = %q, want %q", r.URL, want)
	}
	if !strings.HasPrefix(r.PNG, "data:image/png;base64,") || len(r.PNG) < 200 {
		t.Fatalf("preview-qr png = %.60q, want a PNG data URI", r.PNG)
	}
	// The PNG is checked by its prefix only: random base64 may spell anything.
	low := strings.ToLower(strings.Replace(body, r.PNG, "", 1))
	for _, bad := range []string{"token", "pair", "ticket", "cookie", forwardCookiePrefix, "/.rysh-forward/", strings.ToLower(ports.Token)} {
		if strings.Contains(low, bad) {
			t.Fatalf("preview-qr answer carries %q: %s", bad, body)
		}
	}

	for _, c := range []struct {
		name, port string
		want       int
	}{
		{"not in the pane list", "5432", http.StatusNotFound},
		{"rysh's own listener", fmt.Sprint(own), http.StatusForbidden},
		{"the lan door itself", fmt.Sprint(lanPort), http.StatusForbidden},
		{"not on loopback", "8081", http.StatusUnprocessableEntity},
		{"not a port", "abc", http.StatusBadRequest},
		{"out of range", "70000", http.StatusBadRequest},
		{"missing", "", http.StatusBadRequest},
	} {
		if code, _, body, r := getPreviewQR(t, q(c.port), ports.Token); code != c.want || r.URL != "" || r.PNG != "" {
			t.Errorf("%s: preview-qr = %d %s, want %d and no url or png", c.name, code, body, c.want)
		}
	}

	// The ports scope is needed, and nothing was forwarded.
	viewOnly := x.approved(t, "view")
	if code, _, body, _ := getPreviewQR(t, q("5173"), viewOnly.Token); code != http.StatusForbidden {
		t.Fatalf("preview-qr without the ports scope = %d %s, want 403", code, body)
	}
	if f := x.s.Forwards(); len(f) != 0 {
		t.Fatalf("preview-qr opened %d forwards", len(f))
	}
}
