// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/paneports"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
	"github.com/rysh-ai/rysh-cli-code/internal/web"
)

// Design 120 S2: policy browser.port_forward reaches the running web server,
// and a broken policy turns forwarding off.
func TestPolicyBrowserPortForwardReachesTheWebServer(t *testing.T) {
	nc := newABLATestNATS(t)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	dir := t.TempDir()
	w := &WorkspaceActor{cfg: config.Config{RyshDir: dir}, sessionName: "s1"}
	w.webServer = web.NewServer(freePort(t), "s1", pub, nc, pub.Codecs())
	t.Cleanup(func() { w.policy = policy.Empty(); w.syncPolicyGate() })

	w.policy = w.loadPolicy()
	w.syncPolicyGate()
	if w.webServer.PortForwardAllowed() {
		t.Fatal("port forwarding is on with no policy file")
	}
	if err := os.WriteFile(filepath.Join(dir, policy.FileName), []byte("browser:\n  port_forward: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w.policy = w.loadPolicy()
	w.syncPolicyGate()
	if !w.webServer.PortForwardAllowed() {
		t.Fatal("browser.port_forward: true did not reach the web server")
	}
	if err := os.WriteFile(filepath.Join(dir, policy.FileName), []byte("browser:\n  port_forward: maybe\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w.policy = w.loadPolicy()
	w.syncPolicyGate()
	if w.webServer.PortForwardAllowed() {
		t.Fatal("a broken browser: section left forwarding on")
	}
}

// `##rysh web ports` lists the panes' listeners and refuses a forward the
// policy does not allow, naming the rule.
func TestWebPortsCommand(t *testing.T) {
	nc := newABLATestNATS(t)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	w := &WorkspaceActor{cfg: config.Config{RyshDir: t.TempDir()}, sessionName: "s1"}

	var out bytes.Buffer
	w.handleWebPorts(&out, nil)
	if !strings.Contains(out.String(), "not running") {
		t.Fatalf("##rysh web ports with no server:\n%s", out.String())
	}

	w.webServer = web.NewServer(freePort(t), "s1", pub, nc, pub.Codecs())
	w.webServer.SetPortRoots(func() map[string]int { return map[string]int{"p1": 100} })
	w.webServer.SetPortScanner(func(map[string]int) ([]paneports.Listener, error) {
		return []paneports.Listener{{Port: 5173, Addr: "127.0.0.1", Pane: "p1", PID: 110, Command: "vite"}}, nil
	})
	out.Reset()
	w.handleWebPorts(&out, []string{"list"})
	if s := out.String(); !strings.Contains(s, "5173") || !strings.Contains(s, "p1") || !strings.Contains(s, "vite") ||
		!strings.Contains(s, "http://localhost:5173") {
		t.Fatalf("##rysh web ports list:\n%s", s)
	}
	out.Reset()
	w.handleWebPorts(&out, []string{"forward", "5173"})
	if s := out.String(); !strings.Contains(s, "port_forward") {
		t.Fatalf("##rysh web ports forward with the policy off:\n%s", s)
	}
	if len(w.webServer.Forwards()) != 0 {
		t.Fatal("a refused forward is open")
	}
}

// security-lead ledger 1296 (security-lead-rysh-code 15085 P-1 + 15086 D-1):
// the pane command never mints a forward. Its one-time link carries the
// ticket that buys the forward's cookie, so it must not reach pane output (a
// view-scope device, the scrollback, a recording or a transcript could spend
// it first), and a forward opened from the pane is bound to no device, so no
// revoke closes it. ##rysh web ports keeps list and close; a forward opens
// only from the web UI by a ports-scope device.
func TestWebPortsCommandNeverMintsALink(t *testing.T) {
	nc := newABLATestNATS(t)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	w := &WorkspaceActor{cfg: config.Config{RyshDir: t.TempDir()}, sessionName: "s1"}
	w.webServer = web.NewServer(freePort(t), "s1", pub, nc, pub.Codecs())
	creds, err := web.SaveCredentials(t.TempDir(), "halil", "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	w.webServer.SetHost("127.0.0.1")
	w.webServer.SetCredentials(creds)
	if err := w.webServer.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.webServer.Stop() })
	if err := w.webServer.StartShared("127.0.0.1", freePort(t)); err != nil {
		t.Fatal(err)
	}
	if _, port := w.webServer.SharedAddr(); port == 0 {
		t.Fatal("the shared door is not open: a refusal here would prove nothing")
	}
	w.webServer.SetPortForward(true)
	w.webServer.SetPortRoots(func() map[string]int { return map[string]int{"p1": 100} })
	w.webServer.SetPortScanner(func(map[string]int) ([]paneports.Listener, error) {
		return []paneports.Listener{{Port: 5173, Addr: "127.0.0.1", Pane: "p1", PID: 110, Command: "vite"}}, nil
	})
	t.Cleanup(func() {
		for _, f := range w.webServer.Forwards() {
			_ = w.webServer.CloseForward(f.ID)
		}
	})

	for _, args := range [][]string{nil, {"list"}, {"forward", "5173"}, {"close", "nope"}, {"bogus"}} {
		var out bytes.Buffer
		w.handleWebPorts(&out, args)
		if s := out.String(); strings.Contains(s, "/.rysh-forward/") {
			t.Errorf("##rysh web ports %v wrote the forward entry path (one-time link) to the pane:\n%s", args, s)
		}
	}
	if n := len(w.webServer.Forwards()); n != 0 {
		t.Fatalf("##rysh web ports forward opened %d forward(s) from the pane; only a ports-scope web device may", n)
	}
	var out bytes.Buffer
	w.handleWebPorts(&out, []string{"forward", "5173"})
	if s := out.String(); !strings.Contains(s, "POST /api/ports/forward") {
		t.Fatalf("##rysh web ports forward does not point to the web UI's POST /api/ports/forward:\n%s", s)
	}
}
