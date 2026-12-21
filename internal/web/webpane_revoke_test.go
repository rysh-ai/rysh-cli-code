// SPDX-License-Identifier: Apache-2.0

package web

// Design 120 S3, security-lead-rysh-code 15440 MED-1 (= M-1 of T2 5c3a1839
// ledger 1562), M-2 and LOW-H: the control grace is for
// a device that drops off the network, never for one the owner cut off. A
// revoke (one device or all) and a watch close (the row revoked by another
// daemon, idle or expired) hand the device's panes back to the agent at once,
// also while the device is already in its grace with no socket open.

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/browserpane"
)

func TestWebPaneControlEndsAtOnceOnRevoke(t *testing.T) {
	for _, tc := range []struct {
		name        string
		closedFirst bool // the device is in its grace, no socket open
		revoke      func(t *testing.T, x *reachFixture, id string)
	}{
		{"revoke", false, func(t *testing.T, x *reachFixture, id string) {
			if _, err := x.s.DeviceAdmin().Revoke(id); err != nil {
				t.Fatal(err)
			}
		}},
		{"revoke during the grace", true, func(t *testing.T, x *reachFixture, id string) {
			if _, err := x.s.DeviceAdmin().Revoke(id); err != nil {
				t.Fatal(err)
			}
		}},
		{"revoke all", false, func(t *testing.T, x *reachFixture, _ string) {
			if _, err := x.s.DeviceAdmin().RevokeAll(); err != nil {
				t.Fatal(err)
			}
		}},
		{"revoke all during the grace", true, func(t *testing.T, x *reachFixture, _ string) {
			if _, err := x.s.DeviceAdmin().RevokeAll(); err != nil {
				t.Fatal(err)
			}
		}},
		{"watch close", false, func(t *testing.T, x *reachFixture, id string) {
			// Revoked by another daemon sharing the login: this server's
			// socket watch is what notices it and closes the socket.
			if _, err := OpenDevices(filepath.Join(x.dir, "web-devices.json")).Revoke(id); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := startReachServer(t)
			reg := reachWebPane(x, time.Hour) // a grace no test waits out
			a := x.approved(t, "view", "browser")
			want := "user:" + a.DeviceID

			c, code, err := reachDial(t, x.shared, a.Token, nil)
			if err != nil {
				t.Fatalf("/ws = %d %v", code, err)
			}
			sendWSCommand(t, c, "webpane_take_control", map[string]any{"pane_id": "p1"})
			waitPane(t, "the device to take control", func() bool { return reg.Controller("p1") == want })
			if tc.closedFirst {
				c.Close()
				time.Sleep(150 * time.Millisecond)
				if got := reg.Controller("p1"); got != want {
					t.Fatalf("controller = %q in the grace, want %q", got, want)
				}
			} else {
				defer c.Close()
			}

			tc.revoke(t, x, a.DeviceID)
			waitPane(t, "control to go back to the agent at once", func() bool { return reg.Controller("p1") == "agent" })
		})
	}
}

// A revoke of one device leaves another device's control alone.
func TestWebPaneRevokeLeavesOtherDevicesControl(t *testing.T) {
	x := startReachServer(t)
	reg := reachWebPane(x, time.Hour)
	a := x.approved(t, "view", "browser")
	b := x.approved(t, "view", "browser")

	ca, code, err := reachDial(t, x.shared, a.Token, nil)
	if err != nil {
		t.Fatalf("device a /ws = %d %v", code, err)
	}
	defer ca.Close()
	cb, code, err := reachDial(t, x.shared, b.Token, nil)
	if err != nil {
		t.Fatalf("device b /ws = %d %v", code, err)
	}
	defer cb.Close()
	sendWSCommand(t, ca, "webpane_take_control", map[string]any{"pane_id": "p1"})
	sendWSCommand(t, cb, "webpane_take_control", map[string]any{"pane_id": "p2"})
	waitPane(t, "both devices to take control", func() bool {
		return reg.Controller("p1") == "user:"+a.DeviceID && reg.Controller("p2") == "user:"+b.DeviceID
	})

	if _, err := x.s.DeviceAdmin().Revoke(a.DeviceID); err != nil {
		t.Fatal(err)
	}
	waitPane(t, "device a's pane to go back to the agent", func() bool { return reg.Controller("p1") == "agent" })
	if got := reg.Controller("p2"); got != "user:"+b.DeviceID {
		t.Fatalf("device b's pane controller = %q after device a's revoke, want it kept", got)
	}
}

// narrowDevice sets device id's scopes in the registry file, as a scope change
// from the owner (or another daemon) would; the socket watch picks it up.
func narrowDevice(t *testing.T, x *reachFixture, id string, scopes ...string) {
	t.Helper()
	err := OpenDevices(filepath.Join(x.dir, "web-devices.json")).update(func(f *deviceFile, _ time.Time) error {
		i := deviceIndex(f, id)
		if i < 0 {
			return ErrDeviceUnknown
		}
		f.Devices[i].Scopes = scopes
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// T2 5c3a1839 ledger 1562 M-2 (also 15440 LOW-1): a device whose scope loses
// browser may not drive the pane, so its control goes back at once.
func TestWebPaneScopeLossReleasesControlAtOnce(t *testing.T) {
	x := startReachServer(t)
	reg := reachWebPane(x, time.Hour)
	a := x.approved(t, "view", "browser")
	c, code, err := reachDial(t, x.shared, a.Token, nil)
	if err != nil {
		t.Fatalf("/ws = %d %v", code, err)
	}
	defer c.Close()
	sendWSCommand(t, c, "webpane_take_control", map[string]any{"pane_id": "p1"})
	waitPane(t, "the device to take control", func() bool { return reg.Controller("p1") == "user:"+a.DeviceID })

	narrowDevice(t, x, a.DeviceID, "view")
	waitPane(t, "control to go back to the agent once browser is gone", func() bool { return reg.Controller("p1") == "agent" })
}

// M-2: the grace keeps control only for a device that comes back able to
// drive; a socket without the browser scope does not count.
func TestWebPaneGraceCountsOnlyABrowserSocket(t *testing.T) {
	x := startReachServer(t)
	reg := reachWebPane(x, 600*time.Millisecond)
	a := x.approved(t, "view", "browser")
	c1, code, err := reachDial(t, x.shared, a.Token, nil)
	if err != nil {
		t.Fatalf("/ws = %d %v", code, err)
	}
	sendWSCommand(t, c1, "webpane_take_control", map[string]any{"pane_id": "p1"})
	waitPane(t, "the device to take control", func() bool { return reg.Controller("p1") == "user:"+a.DeviceID })
	c1.Close()
	narrowDevice(t, x, a.DeviceID, "view")

	c2, code, err := reachDial(t, x.shared, a.Token, nil) // back, but view only
	if err != nil {
		t.Fatalf("reconnect /ws = %d %v", code, err)
	}
	defer c2.Close()
	waitPane(t, "control to go back to the agent though a view-only socket is open", func() bool { return reg.Controller("p1") == "agent" })
}

// LOW-H: an owner-door socket holds the lock by a prefixed connection id, so it
// can never equal a device id.
func TestWebPaneOwnerHolderIsAConnectionID(t *testing.T) {
	reg := browserpane.New()
	_, port := newWebPaneShareServer(t, reg, func(string, string) (browserpane.Browser, error) { return &shareBrowser{}, nil })
	a := dialStreamWS(t, port)
	defer a.Close()
	sendWSCommand(t, a, "webpane_take_control", map[string]any{"pane_id": "p1"})
	waitPane(t, "the owner socket to take control", func() bool { return reg.Controller("p1") != "agent" })
	if got := reg.Controller("p1"); !strings.HasPrefix(got, "user:conn:") {
		t.Fatalf("owner-door controller = %q, want user:conn:<connection id>", got)
	}
}
