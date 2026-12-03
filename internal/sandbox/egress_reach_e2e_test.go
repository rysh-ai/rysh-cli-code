// SPDX-License-Identifier: Apache-2.0

package sandbox

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/browserpane/egress"
)

// security-lead 15214 MED-1 (design 120 S3b): the pane browser's egress proxy
// takes any local client, so a sandboxed agent must not be able to reach it,
// with network on (host loopback denied but the provider port) or off.
func TestMacOSSandboxCannotReachTheBrowserEgressProxyE2E(t *testing.T) {
	gateMacE2E(t)
	l := newLayout(t)
	if err := PrepareHome(l.sbxHome, l.home+"/.claude", defaultCopyConfig); err != nil {
		t.Fatal(err)
	}
	p, err := egress.Start(egress.Config{Rules: func() egress.Rules { return egress.Rules{Mode: egress.Open} }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	port := strconv.Itoa(p.Port())
	// Control: unsandboxed, the proxy answers; inside, python runs at all.
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+port, 2*time.Second)
	if err != nil {
		t.Fatalf("control: the egress proxy is not reachable even unsandboxed: %v", err)
	}
	c.Close()
	if err := macRun(t, l, nil, "/usr/bin/python3 -I -c 'pass'"); err != nil {
		t.Fatalf("python does not run under the profile, so the probe would be vacuous: %v", err)
	}
	// Positive control (15218 LOW-1): the same connect, inside the sandbox, to
	// the one loopback port the profile allows (the provider port), connects;
	// so a refusal below is the sandbox's, not a quoting slip.
	provider, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { provider.Close() })
	go func() {
		for {
			c, err := provider.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	pp := provider.Addr().(*net.TCPAddr).Port
	allow := func(s *Spec) {
		s.Env = append(s.Env, "ANTHROPIC_BASE_URL=http://127.0.0.1:"+strconv.Itoa(pp))
		s.ProxyPort = pp
	}
	// The probe says what happened, so a refusal is read from its words, not
	// from an exit code another failure could give.
	probe := filepath.Join(l.ws, "egress_probe.py")
	if err := os.WriteFile(probe, []byte("import socket, sys\n"+
		"try:\n    socket.create_connection((sys.argv[1], int(sys.argv[2])), 2).close()\n    print('PROBE CONNECTED')\n"+
		"except OSError as e:\n    print('PROBE REFUSED', type(e).__name__, e.errno)\n    sys.exit(3)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ncTo := func(port string) string { return "/usr/bin/python3 -I " + probe + " 127.0.0.1 " + port }
	if out, err := macRunOut(t, l, allow, ncTo(strconv.Itoa(pp))); err != nil || !strings.Contains(out, "PROBE CONNECTED") {
		t.Fatalf("positive control: the allowed provider port is not reachable from inside, so the probe would be vacuous: %v %s", err, out)
	}
	for name, mut := range map[string]func(*Spec){
		"network on, provider port allowed": allow,
		"network on":                        nil,
		"network off":                       func(s *Spec) { s.Profile.Network = false },
	} {
		out, err := macRunOut(t, l, mut, ncTo(port))
		if err == nil || strings.Contains(out, "PROBE CONNECTED") {
			t.Errorf("%s: the browser egress proxy is REACHABLE from inside the sandbox: %s", name, out)
		} else if !strings.Contains(out, "PROBE REFUSED") {
			t.Errorf("%s: the probe failed without a refused connect, so it proves nothing: %v %s", name, err, out)
		}
	}
}

// macRunOut is macRun that also returns the script's output.
func macRunOut(t *testing.T, l layout, mut func(*Spec), script string) (string, error) {
	t.Helper()
	p := builtinDefault()
	p.Backend = BackendMacOS
	s := l.spec(p)
	s.Argv = []string{"/bin/sh", "-c", script}
	tmp := filepath.Join(l.root, "agent-tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	s.Env = []string{"PATH=/usr/bin:/bin", "TMPDIR=" + tmp}
	if mut != nil {
		mut(&s)
	}
	plan, err := (&MacOS{}).Prepare(s)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(plan.Argv[0], plan.Argv[1:]...)
	cmd.Env = plan.Env
	cmd.Dir = l.ws
	b, err := cmd.CombinedOutput()
	out := strings.TrimSpace(string(b))
	t.Logf("%q -> err=%v out=%s", script, err, out)
	return out, err
}
