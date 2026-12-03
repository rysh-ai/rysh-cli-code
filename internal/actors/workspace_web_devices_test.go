// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
	"github.com/rysh-ai/rysh-cli-code/internal/web"
)

// `##rysh web devices` works on the registry beside this session's login with
// no web server running (another daemon may serve it): approve with the code
// the phone shows, list, revoke one, revoke --all (which also rotates the
// signing key and keeps the password).
func TestWebDevicesApproveListRevokeWithNoServer(t *testing.T) {
	dir := t.TempDir()
	w := &WorkspaceActor{cfg: config.Config{RyshDir: dir}, sessionName: "s1"}
	before, err := web.SaveCredentialsFor(w.credentialsRef(), "halil", "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	reg := web.OpenDevices(web.DevicesPathFor(w.credentialsRef().Path()))
	dev, code, err := reg.Pending("test phone", "ua", "shared", "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	w.handleWebDevices(&out, nil)
	if !strings.Contains(out.String(), dev.ID) || !strings.Contains(out.String(), "PENDING") {
		t.Fatalf("list must show the pending device, got:\n%s", out.String())
	}

	out.Reset()
	w.handleWebDevices(&out, []string{"approve", dev.ID, code, "view,control"})
	if err := w.takeRyshFailure(); err != nil {
		t.Fatalf("approve failed: %v\n%s", err, out.String())
	}
	got, err := web.OpenDevices(reg.Path()).Check(dev.ID)
	if err != nil || !got.Has("control") || got.Has("files") {
		t.Fatalf("after approve: %+v %v, want view,control", got, err)
	}

	out.Reset()
	w.handleWebDevices(&out, []string{"approve", "d-00000000", "123456"})
	if w.takeRyshFailure() == nil {
		t.Fatalf("approving an unknown device must fail the command:\n%s", out.String())
	}

	out.Reset()
	w.handleWebDevices(&out, []string{"revoke", dev.ID})
	if _, err := web.OpenDevices(reg.Path()).Check(dev.ID); err == nil {
		t.Fatalf("revoke left the device usable:\n%s", out.String())
	}

	out.Reset()
	w.handleWebDevices(&out, []string{"revoke", "--all"})
	if err := w.takeRyshFailure(); err != nil {
		t.Fatalf("revoke --all failed: %v\n%s", err, out.String())
	}
	after, err := web.LoadCredentialsFor(w.credentialsRef())
	if err != nil || after == nil {
		t.Fatalf("login after revoke --all: %v", err)
	}
	if after.Secret == before.Secret {
		t.Error("revoke --all must rotate the signing key")
	}
	if !after.Verify("halil", "s3cret") {
		t.Error("revoke --all must keep the username and password")
	}
}

// The policy's remote: section reaches a running web server on every policy
// load (syncPolicyGate), and a broken policy gives the strictest rules.
func TestPolicyRemoteRulesReachTheWebServer(t *testing.T) {
	nc := newABLATestNATS(t)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	dir := t.TempDir()
	w := &WorkspaceActor{cfg: config.Config{RyshDir: dir}, sessionName: "s1"}
	w.webServer = web.NewServer(freePort(t), "s1", pub, nc, pub.Codecs())
	// A broken policy blocks governed execution process-wide; leave it clear.
	t.Cleanup(func() { w.policy = policy.Empty(); w.syncPolicyGate() })

	// PL-2: approval off binds only from the org or user file.
	orgFile := filepath.Join(t.TempDir(), "org.yaml")
	w.cfg.Policy.OrgFile = orgFile
	if err := os.WriteFile(orgFile, []byte("remote:\n  require_device_approval: false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, policy.FileName),
		[]byte("remote:\n  max_scope: [view, control]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w.policy = w.loadPolicy()
	w.syncPolicyGate()
	got := w.webServer.RemoteRules()
	if got.RequireDeviceApproval || strings.Join(got.MaxScope, ",") != "view,control" {
		t.Fatalf("server rules = %+v, want approval off, max view,control", got)
	}

	if err := os.WriteFile(filepath.Join(dir, policy.FileName), []byte("remote:\n  max_scope: [root]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w.policy = w.loadPolicy()
	w.syncPolicyGate()
	got = w.webServer.RemoteRules()
	if !got.RequireDeviceApproval || strings.Join(got.MaxScope, ",") != "view" {
		t.Fatalf("broken remote: section gave %+v, want approval on, max view", got)
	}
}
