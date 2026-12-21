// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
	"github.com/rysh-ai/rysh-cli-code/internal/web"
)

// Design 119 S2: the policy's lan yes (remote.lan AND lan in remote.routes)
// reaches a running web server; a broken policy takes it away.
func TestPolicyRemoteLANReachesTheWebServer(t *testing.T) {
	nc := newABLATestNATS(t)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	dir := t.TempDir()
	w := &WorkspaceActor{cfg: config.Config{RyshDir: dir}, sessionName: "s1"}
	w.webServer = web.NewServer(freePort(t), "s1", pub, nc, pub.Codecs())
	t.Cleanup(func() { w.policy = policy.Empty(); w.syncPolicyGate() })

	write := func(doc string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, policy.FileName), []byte(doc), 0o644); err != nil {
			t.Fatal(err)
		}
		w.policy = w.loadPolicy()
		w.syncPolicyGate()
	}
	write("remote:\n  lan: true\n")
	if !w.webServer.RemoteRules().LAN {
		t.Fatalf("lan: true with the default routes did not reach the server: %+v", w.webServer.RemoteRules())
	}
	write("remote:\n  lan: true\n  routes: [relay]\n")
	if w.webServer.RemoteRules().LAN {
		t.Fatal("lan reached the server although remote.routes leaves it out")
	}
	write("remote:\n  lan: true\n  routes: [tailscale]\n")
	if w.webServer.RemoteRules().LAN {
		t.Fatal("a broken policy (tailscale, dropped in r5) left lan on")
	}
}

// webLANFixture is a session with a login and a running web server shared on
// a loopback port, the way ##rysh web start leaves it.
func webLANFixture(t *testing.T) (*WorkspaceActor, int) {
	t.Helper()
	nc := newABLATestNATS(t)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	dir := t.TempDir()
	w := &WorkspaceActor{cfg: config.Config{RyshDir: dir}, sessionName: "s1"}
	if _, err := web.SaveCredentialsFor(w.credentialsRef(), "halil", "s3cret"); err != nil {
		t.Fatal(err)
	}
	w.webServer = web.NewServer(freePort(t), "s1", pub, nc, pub.Codecs())
	w.webServer.SetHost("127.0.0.1")
	w.webServer.SetControl(true)
	w.webServer.TrackCredentialsRef(w.credentialsRef())
	if err := w.webServer.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.webServer.Stop() })
	t.Cleanup(func() { w.policy = policy.Empty(); w.syncPolicyGate() })
	shared := freePort(t)
	if err := w.webServer.StartShared("127.0.0.1", shared); err != nil {
		t.Fatal(err)
	}
	return w, shared
}

// ##rysh web lan start is refused unless the policy says lan; with it the
// door opens on TLS and the command shows the address and the fingerprint.
func TestWebLANStartNeedsThePolicy(t *testing.T) {
	w, _ := webLANFixture(t)
	port := strconv.Itoa(freePort(t))
	var out strings.Builder
	w.handleWebLAN(&out, []string{"start", "--bind", "127.0.0.1", "--port", port})
	if w.takeRyshFailure() == nil || !strings.Contains(out.String(), "remote.lan") {
		t.Fatalf("lan start without the policy must fail and name remote.lan:\n%s", out.String())
	}
	if err := os.WriteFile(filepath.Join(w.cfg.RyshDir, policy.FileName), []byte("remote:\n  lan: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w.policy = w.loadPolicy()
	w.syncPolicyGate()
	out.Reset()
	w.handleWebLAN(&out, []string{"start", "--bind", "127.0.0.1", "--port", port})
	if err := w.takeRyshFailure(); err != nil {
		t.Fatalf("lan start with the policy failed: %v\n%s", err, out.String())
	}
	fp := w.webServer.LANFingerprint()
	if fp == "" || !strings.Contains(out.String(), "https://127.0.0.1:"+port) || !strings.Contains(out.String(), fp) {
		t.Fatalf("lan start output must show the https address and the fingerprint %q:\n%s", fp, out.String())
	}
	out.Reset()
	w.handleWebLAN(&out, []string{"stop"})
	if _, p := w.webServer.LANAddr(); p != 0 {
		t.Fatalf("lan stop left the door open:\n%s", out.String())
	}
}

// ##rysh web pair for a view device: the link (fragment with the code), a QR
// of it, the expiry, and that the new device still signs in with the
// password. No door open, no link.
func TestWebPairPrintsLinkAndQRNeverAToken(t *testing.T) {
	w, shared := webLANFixture(t)
	var out strings.Builder
	w.handleWebPair(&out, []string{"--scope", "view"})
	if err := w.takeRyshFailure(); err != nil {
		t.Fatalf("pair failed: %v\n%s", err, out.String())
	}
	s := out.String()
	if !strings.Contains(s, "http://127.0.0.1:"+strconv.Itoa(shared)+"/#pair=") || !strings.Contains(s, "█") ||
		!strings.Contains(s, "10 min") || !strings.Contains(s, "password") {
		t.Fatalf("pair output must show the link, a QR, the 10 min expiry and the password note:\n%s", s)
	}
	// security-lead 15400 LOW-1: a shared-door link is plain HTTP; the line says so and names the lan door.
	if !strings.Contains(s, "plain HTTP") || !strings.Contains(s, "##rysh web lan start") {
		t.Fatalf("a shared-door pairing link must be called plain HTTP and point at the lan door:\n%s", s)
	}
	if strings.Contains(strings.ToLower(s), "token=") || strings.Contains(strings.ToLower(s), "bearer") {
		t.Fatalf("pair output carries a token:\n%s", s)
	}

	out.Reset()
	w.handleWebPair(&out, []string{"--scope", "root"})
	if w.takeRyshFailure() == nil {
		t.Fatalf("pair with an unknown scope must fail:\n%s", out.String())
	}

	_ = w.webServer.StopShared()
	out.Reset()
	w.handleWebPair(&out, nil)
	if w.takeRyshFailure() == nil {
		t.Fatalf("pair with no shared or lan door must fail:\n%s", out.String())
	}
}

// security-lead 15403 PR-1 (T2 5c3a1839 ledger 1544): pane output is streamed
// to every web device and kept in scrollback, so a pairing above view never
// puts its code there: the link and QR go to owner-only files beside the login
// and the pane shows only their paths. PR-2: such a pairing needs the lan
// door (HTTPS); on the plain-HTTP shared door it is refused before a code is made.
func TestWebPairAboveViewNeverPrintsTheCode(t *testing.T) {
	w, _ := webLANFixture(t)
	var out strings.Builder
	w.handleWebPair(&out, []string{"--scope", "view,control"})
	if w.takeRyshFailure() == nil || !strings.Contains(out.String(), "##rysh web lan start") || strings.Contains(out.String(), "pair=") {
		t.Fatalf("an above-view pair with only the shared door must be refused and name the lan door:\n%s", out.String())
	}
	dir := web.PairDirFor(w.credentialsRef().Path())
	if dir == "" {
		t.Fatal("PairDirFor gave no directory beside the login")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*")); len(left) != 0 {
		t.Fatalf("a refused pair left files: %v", left)
	}

	if err := os.WriteFile(filepath.Join(w.cfg.RyshDir, policy.FileName), []byte("remote:\n  lan: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w.policy = w.loadPolicy()
	w.syncPolicyGate()
	out.Reset()
	w.handleWebLAN(&out, []string{"start", "--bind", "127.0.0.1", "--port", strconv.Itoa(freePort(t))})
	if err := w.takeRyshFailure(); err != nil {
		t.Fatalf("lan start: %v\n%s", err, out.String())
	}

	out.Reset()
	w.handleWebPair(&out, []string{"--scope", "view,control"})
	if err := w.takeRyshFailure(); err != nil {
		t.Fatalf("above-view pair with the lan door failed: %v\n%s", err, out.String())
	}
	printed := out.String()
	txts, _ := filepath.Glob(filepath.Join(dir, "*.txt"))
	pngs, _ := filepath.Glob(filepath.Join(dir, "*.png"))
	if len(txts) != 1 || len(pngs) != 1 {
		t.Fatalf("want one link file and one QR file in %s, got %v %v\n%s", dir, txts, pngs, printed)
	}
	for _, f := range append(txts, pngs...) {
		if err := privfile.Check(f); err != nil {
			t.Fatalf("%s is not owner-only: %v", f, err)
		}
		if !strings.Contains(printed, f) {
			t.Fatalf("the pane must name %s:\n%s", f, printed)
		}
	}
	body, err := os.ReadFile(txts[0])
	if err != nil {
		t.Fatal(err)
	}
	i := strings.Index(string(body), "https://")
	if i < 0 {
		t.Fatalf("link file has no https link")
	}
	u, err := url.Parse(strings.Fields(string(body)[i:])[0])
	if err != nil {
		t.Fatal(err)
	}
	frag, _ := url.ParseQuery(u.Fragment)
	code := frag.Get("pair")
	if code == "" || frag.Get("fp") != w.webServer.LANFingerprint() {
		t.Fatalf("link file link = %s", u)
	}
	if strings.Contains(printed, code) || strings.Contains(printed, "pair=") || strings.Contains(printed, "█") {
		t.Fatalf("an above-view pairing code reached the pane output:\n%s", printed)
	}
	png, err := os.ReadFile(pngs[0])
	if err != nil || !strings.HasPrefix(string(png), "\x89PNG") {
		t.Fatalf("QR file is not a PNG: %v", err)
	}
}
