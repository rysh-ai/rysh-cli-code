// SPDX-License-Identifier: Apache-2.0

package web

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Design 119 S1: the device registry behind the web login.

type devClock struct{ t time.Time }

func (c *devClock) now() time.Time { return c.t }

func newTestDevices(t *testing.T) (*Devices, *devClock, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "web-devices.json")
	clk := &devClock{t: time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)}
	d := OpenDevices(path)
	d.now = clk.now
	return d, clk, path
}

var host = Approver{Host: true, MaxScope: allScopes()}

func allScopes() []string { return []string{"view", "control", "files", "browser", "ports", "admin"} }

// The paths are host paths (DevicesPathFor joins with the host separator), so
// the slash literals go through filepath.FromSlash: a no-op on unix, "\" on
// Windows (G10 Windows run).
func TestDevicesPathFollowsTheLoginFile(t *testing.T) {
	for in, want := range map[string]string{
		"/p/.rysh/web-auth.json":       "/p/.rysh/web-devices.json",
		"/p/.rysh/web/main-auth.json":  "/p/.rysh/web/main-devices.json",
		"/p/.rysh/web/s.x-1-auth.json": "/p/.rysh/web/s.x-1-devices.json",
	} {
		in, want := filepath.FromSlash(in), filepath.FromSlash(want)
		if got := DevicesPathFor(in); got != want {
			t.Errorf("DevicesPathFor(%s) = %s, want %s", in, got, want)
		}
	}
	if DevicesPathFor("") != "" {
		t.Error("no login file must give no registry path")
	}
}

func TestPendingDeviceGetsACodeTheFileNeverHolds(t *testing.T) {
	d, _, path := newTestDevices(t)
	dev, code, err := d.Pending("phone", "UA/1", "shared", "10.0.0.5:4000")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[0-9]{6}$`).MatchString(code) || dev.ID == "" || dev.Approved() {
		t.Fatalf("pending = %+v code %q", dev, code)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), code) {
		t.Fatal("the registry file holds the approval code")
	}
	if !ownerOnly(t, path) {
		t.Fatalf("registry %s is not owner-only (want 0600)", path)
	}
	if _, err := d.Check(dev.ID); !errors.Is(err, ErrDevicePending) {
		t.Fatalf("Check(pending) = %v, want ErrDevicePending", err)
	}
}

func TestHostApprovesWithIDAndCodeAndScopeIsClamped(t *testing.T) {
	d, _, _ := newTestDevices(t)
	dev, code, _ := d.Pending("phone", "UA", "shared", "a")
	if _, err := d.Approve(dev.ID, code, []string{"view", "admin"}, Approver{Host: true, MaxScope: []string{"view", "control"}}); err == nil {
		t.Fatal("approval granted a scope above the policy's max_scope")
	}
	got, err := d.Approve(dev.ID, code, nil, host)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Approved() || strings.Join(got.Scopes, ",") != "view" {
		t.Fatalf("approved = %+v, want default scope view", got)
	}
	if _, err := d.Check(dev.ID); err != nil {
		t.Fatalf("Check(approved) = %v", err)
	}
	if _, err := d.Approve(dev.ID, code, nil, host); err == nil {
		t.Fatal("a used code approved again")
	}
}

// R-1: with no approved device yet, only the host approves.
func TestFirstDeviceIsApprovedOnTheHostOnly(t *testing.T) {
	d, _, _ := newTestDevices(t)
	dev, code, _ := d.Pending("phone", "UA", "shared", "a")
	if _, err := d.Approve(dev.ID, code, nil, Approver{Admin: true, MaxScope: allScopes()}); err == nil || !strings.Contains(err.Error(), "host") {
		t.Fatalf("web approval of the first device = %v, want a host-only refusal", err)
	}
	if _, err := d.Approve(dev.ID, code, nil, host); err != nil {
		t.Fatalf("host approval: %v", err)
	}
}

// R-2: device id + code + admin, and at most 20 attempts an hour.
func TestApprovalNeedsIDCodeAndAdminAndIsRateLimited(t *testing.T) {
	d, clk, _ := newTestDevices(t)
	first, code, _ := d.Pending("laptop", "UA", "shared", "a")
	if _, err := d.Approve(first.ID, code, []string{"admin"}, host); err != nil {
		t.Fatal(err)
	}
	dev, code, _ := d.Pending("phone", "UA", "shared", "b")
	if _, err := d.Approve("", code, nil, Approver{Admin: true, MaxScope: allScopes()}); err == nil {
		t.Fatal("a code without its device id approved something")
	}
	if _, err := d.Approve(dev.ID, code, nil, Approver{MaxScope: allScopes()}); err == nil {
		t.Fatal("a web approver without admin approved a device")
	}
	if _, err := d.Approve(dev.ID, code, nil, Approver{Admin: true, MaxScope: allScopes()}); err != nil {
		t.Fatalf("admin web approval: %v", err)
	}
	// 4 attempts so far this hour (every call counts, right or wrong); 16
	// more reach 20, and the 21st is refused.
	for i := 0; i < 16; i++ {
		_, _ = d.Approve("d-nope", "000000", nil, host)
	}
	other, code2, _ := d.Pending("tablet", "UA", "shared", "c")
	if _, err := d.Approve(other.ID, code2, nil, host); err == nil || !strings.Contains(err.Error(), "too many") {
		t.Fatalf("21st attempt = %v, want too many", err)
	}
	clk.t = clk.t.Add(61 * time.Minute)
	other, code2, _ = d.Pending("tablet", "UA", "shared", "c")
	if _, err := d.Approve(other.ID, code2, nil, host); err != nil {
		t.Fatalf("after the hour: %v", err)
	}
}

func TestCodeLimits(t *testing.T) {
	d, clk, _ := newTestDevices(t)
	dev, code, _ := d.Pending("phone", "UA", "shared", "a")
	clk.t = clk.t.Add(11 * time.Minute)
	if _, err := d.Approve(dev.ID, code, nil, host); err == nil {
		t.Fatal("an expired code approved")
	}
	dev, code, _ = d.Pending("phone", "UA", "shared", "a")
	wrong := "000000"
	if code == wrong {
		wrong = "111111"
	}
	for i := 0; i < 5; i++ {
		_, _ = d.Approve(dev.ID, wrong, nil, host)
	}
	if _, err := d.Approve(dev.ID, code, nil, host); err == nil {
		t.Fatal("the right code still approved after 5 wrong ones")
	}
	for i := 0; i < 3; i++ {
		if _, _, err := d.Pending("p", "UA", "shared", "a"); err != nil {
			t.Fatalf("pending %d: %v", i+1, err)
		}
	}
	if _, _, err := d.Pending("p4", "UA", "shared", "a"); err == nil {
		t.Fatal("a 4th pending device was accepted")
	}
}

func TestCheckRefusesRevokedIdleAndUnknown(t *testing.T) {
	d, clk, _ := newTestDevices(t)
	a, _ := d.Grant("a", "UA", "shared", "x", []string{"view"})
	b, _ := d.Grant("b", "UA", "shared", "x", []string{"view"})
	if _, err := d.Revoke(a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Check(a.ID); !errors.Is(err, ErrDeviceRevoked) {
		t.Fatalf("revoked = %v", err)
	}
	if _, err := d.Check("d-unknown"); !errors.Is(err, ErrDeviceUnknown) {
		t.Fatalf("unknown = %v", err)
	}
	clk.t = clk.t.Add(31 * 24 * time.Hour)
	if _, err := d.Check(b.ID); !errors.Is(err, ErrDeviceExpired) {
		t.Fatalf("idle 31 d = %v", err)
	}
}

func TestTouchKeepsADeviceAliveUntilTheAbsoluteLimit(t *testing.T) {
	d, clk, _ := newTestDevices(t)
	a, _ := d.Grant("a", "UA", "shared", "x", []string{"view"})
	for day := 0; day < 89; day += 20 {
		clk.t = clk.t.Add(20 * 24 * time.Hour)
		if _, err := d.Check(a.ID); err != nil && day+20 < 90 {
			t.Fatalf("day %d: %v", day+20, err)
		}
		d.Touch(a.ID)
	}
	clk.t = clk.t.Add(15 * 24 * time.Hour)
	if _, err := d.Check(a.ID); !errors.Is(err, ErrDeviceExpired) {
		t.Fatalf("past 90 d = %v, want expired", err)
	}
}

// Two daemons share a login: a revoke written by one is seen by the other, and
// the other's later write (a last-seen touch) does not bring the row back.
func TestRevokeFromAnotherDaemonIsSeenAndNeverLost(t *testing.T) {
	a, clk, path := newTestDevices(t)
	b := OpenDevices(path)
	b.now = clk.now
	dev, _ := a.Grant("phone", "UA", "shared", "x", []string{"view"})
	if _, err := a.Check(dev.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Revoke(dev.ID); err != nil {
		t.Fatal(err)
	}
	clk.t = clk.t.Add(2 * time.Hour)
	a.Touch(dev.ID)
	if _, err := a.Check(dev.ID); !errors.Is(err, ErrDeviceRevoked) {
		t.Fatalf("daemon A after B's revoke = %v", err)
	}
	if _, err := OpenDevices(path).Check(dev.ID); !errors.Is(err, ErrDeviceRevoked) {
		t.Fatalf("on disk after A's touch = %v, want still revoked", err)
	}
}

func TestRevokeAllAndMemoryOnly(t *testing.T) {
	d, _, _ := newTestDevices(t)
	a, _ := d.Grant("a", "UA", "shared", "x", []string{"view"})
	b, _ := d.Grant("b", "UA", "shared", "x", []string{"view"})
	if n, err := d.RevokeAll(); err != nil || n != 2 {
		t.Fatalf("RevokeAll = %d, %v", n, err)
	}
	for _, id := range []string{a.ID, b.ID} {
		if _, err := d.Check(id); !errors.Is(err, ErrDeviceRevoked) {
			t.Fatalf("%s after revoke-all = %v", id, err)
		}
	}
	m := OpenDevices("")
	g, err := m.Grant("a", "UA", "shared", "x", []string{"view"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Check(g.ID); err != nil {
		t.Fatalf("memory-only registry: %v", err)
	}
}
