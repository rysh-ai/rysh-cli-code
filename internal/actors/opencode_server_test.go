// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/courier"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// N3-CX part 1: ##opencode asks exec-clean (in the pane) for a private
// loopback server, then adopts what exec-clean hands back: the courier gets
// the server, its password and the session, and steers the running turn.

func TestNewOpenCodeSessionID(t *testing.T) {
	re := regexp.MustCompile(`^ses_[A-Za-z0-9]{26}$`)
	a, b := newOpenCodeSessionID(), newOpenCodeSessionID()
	if !re.MatchString(a) || a == b {
		t.Fatalf("ids %q %q", a, b)
	}
}

func TestOpenCodeLaunchPlanAndCommand(t *testing.T) {
	rysh := t.TempDir()
	dir := filepath.Join(rysh, "opencode")
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "pane-1.json"), []byte("stale"), 0o600)
	l := prepareOpenCodeLaunch(rysh, "pane-1", "--model x/y")
	if !strings.HasPrefix(l.Session, "ses_") || l.Handoff != filepath.Join(dir, "pane-1.json") {
		t.Fatalf("launch = %+v", l)
	}
	if di, _ := os.Stat(dir); wintest.PermDiffers(t, di.Mode(), 0o700) {
		t.Fatalf("handoff dir mode %v", di.Mode().Perm())
	}
	if _, err := os.Stat(l.Handoff); !os.IsNotExist(err) {
		t.Fatal("a stale handoff was left for the new launch to adopt")
	}
	if !clearsOpenCodeStamps(l.Meta) {
		t.Fatalf("a launch must clear the old stamps until the new server is adopted: %v", l.Meta)
	}
	cmd := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentOpenCode, Args: "--model x/y", OpenCode: l})
	if !strings.Contains(cmd, "--opencode-server "+shellQuoteAnyShell(l.Handoff)+" -- opencode --session '"+l.Session+"' --model x/y") {
		t.Fatalf("command = %q", cmd)
	}
}

func TestOpenCodeLaunchPlanOff(t *testing.T) {
	for name, args := range map[string]string{"--server": "--server http://x:1", "--standalone": "--standalone", "-s": "-s ses_mine", "--session": "--session=ses_mine"} {
		l := prepareOpenCodeLaunch(t.TempDir(), "pane-2", args)
		if l.Handoff != "" || l.Session != "" || !clearsOpenCodeStamps(l.Meta) || !strings.Contains(l.Note, "off") {
			t.Errorf("%s: %+v", name, l)
		}
	}
	if l := prepareOpenCodeLaunch("", "pane-2", ""); l.Handoff != "" || !clearsOpenCodeStamps(l.Meta) {
		t.Errorf("no rysh dir: %+v", l)
	}
	cmd := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentOpenCode, Args: "--standalone"})
	if strings.Contains(cmd, "--opencode-server") || strings.Contains(cmd, "--session") {
		t.Fatalf("plain command = %q", cmd)
	}
}

func writeHandoff(t *testing.T, path, url, pw string, mode os.FileMode) {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"url": url, "password": pw})
	if err := os.WriteFile(path, b, mode); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(path, mode)
}

func TestAdoptOpenCodeHandoff(t *testing.T) {
	if runtime.GOOS == "windows" {
		// agentenv OC-2: exec-clean never writes a handoff on Windows (no lease
		// passes there), and the adopt's private-file check has no Windows
		// meaning, so it refuses every handoff (TestAdoptOpenCodeHandoffRefuses).
		t.Skip("SKIP on windows (NOT a pass): the opencode server handoff is unix only; adopting one is not checked here")
	}
	const pw = "fake-oc-pw-not-real-0123456789abcdef"
	dir := t.TempDir()
	path := filepath.Join(dir, "pane-3.json")
	writeHandoff(t, path, "http://127.0.0.1:41234", pw, 0o600)
	t.Cleanup(func() { forgetOpenCodeServer("pane-3") })
	meta, err := adoptOpenCodeHandoff("pane-3", path, "ses_abc", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, kv := range meta {
		m[kv[0]] = kv[1]
	}
	if m[courier.MetaOpenCodeServer] != "http://127.0.0.1:41234" || m[courier.MetaOpenCodeSession] != "ses_abc" {
		t.Fatalf("meta = %v", m)
	}
	if courier.OpenCodePassword("pane-3") != pw {
		t.Fatal("the courier does not get the adopted server's password")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("the handoff (it holds the password) was not removed")
	}
	forgetOpenCodeServer("pane-3")
	if courier.OpenCodePassword("pane-3") != "" {
		t.Fatal("a forgotten pane still hands out its password")
	}
}

func TestAdoptOpenCodeHandoffRefuses(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.json")
	writeHandoff(t, bad, "http://10.0.0.5:4096", "fake-oc-pw-not-real", 0o600)
	open := filepath.Join(dir, "open.json")
	writeHandoff(t, open, "http://127.0.0.1:41234", "fake-oc-pw-not-real", 0o644)
	for name, p := range map[string]string{"non-loopback": bad, "readable by others": open} {
		if _, err := adoptOpenCodeHandoff("pane-4", p, "ses_abc", time.Second); err == nil {
			t.Errorf("%s: adopted", name)
		}
		if courier.OpenCodePassword("pane-4") != "" {
			t.Errorf("%s: a password was registered", name)
		}
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s: the refused handoff was left on disk", name)
		}
	}
	if _, err := adoptOpenCodeHandoff("pane-4", filepath.Join(dir, "never.json"), "ses_abc", 100*time.Millisecond); err == nil {
		t.Error("a handoff that never came was adopted")
	}
}

func clearsOpenCodeStamps(meta [][2]string) bool {
	m := map[string]string{}
	for _, kv := range meta {
		m[kv[0]] = kv[1]
	}
	v1, ok1 := m[courier.MetaOpenCodeServer]
	v2, ok2 := m[courier.MetaOpenCodeSession]
	return ok1 && ok2 && v1 == "" && v2 == ""
}

func TestOpenCodeStampsAreReserved(t *testing.T) {
	for _, k := range []string{courier.MetaOpenCodeServer, courier.MetaOpenCodeSession} {
		if metaKeyReserved(k) == "" {
			t.Errorf("%s is not reserved: a pane could point the courier at another server", k)
		}
	}
}
